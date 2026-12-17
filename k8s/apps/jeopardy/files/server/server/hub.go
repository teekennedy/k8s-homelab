package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/coder/websocket"

	"git.msng.to/teekennedy/k8s-homelab/jeopardy/game"
)

const (
	pingEvery   = 2 * time.Second
	rttSamples  = 5
	sendBuffer  = 64
	writeWait   = 5 * time.Second
	presenceLag = 150 * time.Millisecond
)

// Hub holds every WebSocket connection and pushes each its view of the game
// after every change.
type Hub struct {
	g   *game.Game
	log *slog.Logger

	mu    sync.Mutex
	conns map[*Conn]struct{}

	presenceMu      sync.Mutex
	presencePending bool
}

// NewHub wires the hub to the game's change notifications.
func NewHub(g *game.Game, log *slog.Logger) *Hub {
	h := &Hub{g: g, log: log, conns: map[*Conn]struct{}{}}
	g.SetNotify(h.onChange)
	return h
}

// Conn is one WebSocket.
type Conn struct {
	hub  *Hub
	ws   *websocket.Conn
	role string
	user string // presenter's name

	mu       sync.Mutex
	playerID string
	token    string
	rtts     []float64
	pings    map[int]time.Time
	nextPing int
	lastSent int64

	send   chan []byte
	cancel context.CancelFunc
}

func (c *Conn) player() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.playerID
}

func (c *Conn) setPlayer(id, token string) {
	c.mu.Lock()
	c.playerID, c.token = id, token
	c.mu.Unlock()
}

// rtt is the worst recent round trip, in milliseconds.
func (c *Conn) rtt() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	worst := 0.0
	for _, r := range c.rtts {
		worst = max(worst, r)
	}
	return worst
}

// --- game.Presence ------------------------------------------------------------

func (h *Hub) PlayerOnline(playerID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for c := range h.conns {
		if c.role == game.RoleContestant && c.player() == playerID {
			n++
		}
	}
	return n
}

func (h *Hub) TVs() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for c := range h.conns {
		if c.role == game.RoleTV {
			n++
		}
	}
	return n
}

func (h *Hub) Presenters() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for c := range h.conns {
		if c.role == game.RolePresenter && !slices.Contains(out, c.user) {
			out = append(out, c.user)
		}
	}
	sort.Strings(out)
	return out
}

// --- broadcasting -------------------------------------------------------------

func (h *Hub) snapshot() []*Conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]*Conn, 0, len(h.conns))
	for c := range h.conns {
		out = append(out, c)
	}
	return out
}

func (h *Hub) onChange(evs []game.Event) {
	conns := h.snapshot()
	if slices.ContainsFunc(evs, func(ev game.Event) bool { return ev.Type == game.EventRevalidate }) {
		h.revalidate(conns)
	}
	for _, c := range conns {
		h.pushState(c)
	}
	for _, ev := range evs {
		if ev.Type != game.EventRevalidate {
			deliver(conns, ev)
		}
	}
}

// deliver sends an event to the connections it is for.
func deliver(conns []*Conn, ev game.Event) {
	b, _ := json.Marshal(ev)
	for _, c := range conns {
		if ev.Role != "" && ev.Role != c.role {
			continue
		}
		if ev.PlayerID != "" && ev.PlayerID != c.player() {
			continue
		}
		c.enqueue(b)
	}
}

// revalidate signs out devices whose token was revoked and moves merged ones
// to their new player.
func (h *Hub) revalidate(conns []*Conn) {
	for _, c := range conns {
		if c.role != game.RoleContestant {
			continue
		}
		c.mu.Lock()
		tok, had := c.token, c.playerID
		c.mu.Unlock()
		if had == "" {
			continue
		}
		id, ok := h.g.PlayerForToken(tok)
		if !ok {
			c.setPlayer("", "")
			c.enqueue([]byte(`{"type":"signedOut","text":"This device was signed out. If your name was claimed on another phone, that phone is you now."}`))
			continue
		}
		if id != had {
			c.setPlayer(id, tok)
		}
	}
}

func (h *Hub) pushState(c *Conn) {
	b, v, err := h.g.ViewJSON(c.role, c.player(), c.user, h)
	if err != nil {
		h.log.Error("rendering view", "err", err)
		return
	}
	c.mu.Lock()
	stale := v < c.lastSent
	if !stale {
		c.lastSent = v
	}
	c.mu.Unlock()
	if !stale {
		c.enqueue(b)
	}
}

// presenceChanged pushes everyone's state soon, coalescing a burst of
// reconnects into one round of pushes.
func (h *Hub) presenceChanged() {
	h.presenceMu.Lock()
	defer h.presenceMu.Unlock()
	if h.presencePending {
		return
	}
	h.presencePending = true
	time.AfterFunc(presenceLag, func() {
		h.presenceMu.Lock()
		h.presencePending = false
		h.presenceMu.Unlock()
		for _, c := range h.snapshot() {
			h.forcePush(c)
		}
	})
}

// forcePush sends the state even if its version was already sent, because
// something outside the game state (presence) changed.
func (h *Hub) forcePush(c *Conn) {
	b, v, err := h.g.ViewJSON(c.role, c.player(), c.user, h)
	if err != nil {
		return
	}
	c.mu.Lock()
	c.lastSent = max(c.lastSent, v)
	c.mu.Unlock()
	c.enqueue(b)
}

func (c *Conn) enqueue(b []byte) {
	select {
	case c.send <- b:
	default:
		// A phone that can't keep up gets disconnected; it reconnects and
		// receives the current state.
		c.hub.log.Warn("send buffer full, dropping connection", "role", c.role)
		c.cancel()
	}
}

func (c *Conn) sendJSON(v any) {
	b, err := json.Marshal(v)
	if err == nil {
		c.enqueue(b)
	}
}

// --- connection lifecycle -----------------------------------------------------

// Serve runs a connection until it closes.
func (h *Hub) Serve(ctx context.Context, ws *websocket.Conn, role, user string, handle func(*Conn, []byte)) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := &Conn{hub: h, ws: ws, role: role, user: user, send: make(chan []byte, sendBuffer), cancel: cancel, pings: map[int]time.Time{}}
	h.mu.Lock()
	h.conns[c] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.conns, c)
		h.mu.Unlock()
		h.presenceChanged()
		_ = ws.CloseNow()
	}()

	go c.writeLoop(ctx)
	c.ping()
	h.forcePush(c)
	h.presenceChanged()

	ticker := time.NewTicker(pingEvery)
	defer ticker.Stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.ping()
			}
		}
	}()

	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var head struct {
			Type string `json:"type"`
			ID   int    `json:"id"`
		}
		if json.Unmarshal(data, &head) != nil {
			continue
		}
		if head.Type == "pong" {
			c.pong(head.ID)
			continue
		}
		handle(c, data)
	}
}

func (c *Conn) ping() {
	c.mu.Lock()
	c.nextPing++
	id := c.nextPing
	c.pings[id] = time.Now()
	for k := range c.pings {
		if k < id-10 {
			delete(c.pings, k)
		}
	}
	c.mu.Unlock()
	c.sendJSON(map[string]any{"type": "ping", "id": id})
}

func (c *Conn) pong(id int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sent, ok := c.pings[id]
	if !ok {
		return
	}
	delete(c.pings, id)
	c.rtts = append(c.rtts, float64(time.Since(sent))/float64(time.Millisecond))
	if len(c.rtts) > rttSamples {
		c.rtts = c.rtts[len(c.rtts)-rttSamples:]
	}
}

func (c *Conn) writeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case b := <-c.send:
			wctx, cancel := context.WithTimeout(ctx, writeWait)
			err := c.ws.Write(wctx, websocket.MessageText, b)
			cancel()
			if err != nil {
				c.cancel()
				return
			}
		}
	}
}
