package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.msng.to/teekennedy/k8s-homelab/jeopardy/game"
)

// view is the part of a page's state these tests read.
type view struct {
	Me *struct {
		ID     string `json:"id"`
		TeamID string `json:"teamId"`
	} `json:"me"`
	Teams []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"teams"`
	Buzzer *struct {
		State string `json:"state"`
	} `json:"buzzer"`
	Clue *struct {
		ID          string `json:"id"`
		Phase       string `json:"phase"`
		OpenSeq     int    `json:"openSeq"`
		BuzzersOpen bool   `json:"buzzersOpen"`
		Answer      string `json:"answer"`
		Answering   *struct {
			ID string `json:"id"`
		} `json:"answering"`
		Queue []struct {
			ID string `json:"id"`
		} `json:"queue"`
	} `json:"clue"`
}

type env struct {
	t      *testing.T
	g      *game.Game
	public *httptest.Server
	admin  *httptest.Server
}

func newEnv(t *testing.T, st game.Settings) *env {
	t.Helper()
	g := game.New(nil, game.RealClock{}, nil)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := New(g, Config{MediaDir: t.TempDir(), PublicURL: "https://jeopardy.example", MaxUpload: 1 << 20}, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.SetSettings("test", st); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, g: g, public: httptest.NewServer(srv.Public()), admin: httptest.NewServer(srv.Admin())}
	t.Cleanup(func() { e.public.Close(); e.admin.Close() })
	return e
}

// client is a phone, the TV or a presenter's laptop.
type client struct {
	t  *testing.T
	ws *websocket.Conn
	// Simulated Wi-Fi: every message this client sends is held this long.
	uplink time.Duration

	mu     sync.Mutex
	raw    json.RawMessage
	st     view
	msgs   []map[string]any
	ref    int
	onView func(view, time.Time)
}

func (e *env) dial(path string, uplink time.Duration, header http.Header) *client {
	e.t.Helper()
	base := e.public.URL
	if strings.HasPrefix(path, "/presenter") {
		base = e.admin.URL
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+path, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		e.t.Fatalf("dial %s: %v", path, err)
	}
	ws.SetReadLimit(16 << 20)
	c := &client{t: e.t, ws: ws, uplink: uplink}
	e.t.Cleanup(func() { _ = ws.CloseNow() })
	go c.readLoop()
	return c
}

func (c *client) readLoop() {
	for {
		_, b, err := c.ws.Read(context.Background())
		if err != nil {
			return
		}
		at := time.Now()
		var m map[string]json.RawMessage
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		var typ string
		_ = json.Unmarshal(m["type"], &typ)
		switch typ {
		case "ping":
			var id int
			_ = json.Unmarshal(m["id"], &id)
			go c.sendRaw(map[string]any{"type": "pong", "id": id})
		case "state":
			var v view
			_ = json.Unmarshal(m["state"], &v)
			c.mu.Lock()
			c.raw, c.st = m["state"], v
			cb := c.onView
			c.mu.Unlock()
			if cb != nil {
				cb(v, at)
			}
		default:
			var mm map[string]any
			_ = json.Unmarshal(b, &mm)
			c.mu.Lock()
			c.msgs = append(c.msgs, mm)
			c.mu.Unlock()
		}
	}
}

func (c *client) sendRaw(v map[string]any) {
	if c.uplink > 0 {
		time.Sleep(c.uplink)
	}
	b, _ := json.Marshal(v)
	_ = c.ws.Write(context.Background(), websocket.MessageText, b)
}

// do sends an action and waits for its reply.
func (c *client) do(v map[string]any) map[string]any {
	c.t.Helper()
	c.mu.Lock()
	c.ref++
	ref := c.ref
	c.mu.Unlock()
	v["ref"] = ref
	c.sendRaw(v)
	var got map[string]any
	c.waitMsg(func(m map[string]any) bool {
		if r, ok := m["ref"].(float64); ok && int(r) == ref {
			got = m
			return true
		}
		return false
	})
	return got
}

func (c *client) mustDo(v map[string]any) {
	c.t.Helper()
	if r := c.do(v); r["type"] != "ok" && r["type"] != "token" {
		c.t.Fatalf("%v: %v", v["type"], r)
	}
}

func (c *client) waitMsg(match func(map[string]any) bool) {
	c.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		for _, m := range c.msgs {
			if match(m) {
				c.mu.Unlock()
				return
			}
		}
		c.mu.Unlock()
		time.Sleep(2 * time.Millisecond)
	}
	c.t.Fatal("timed out waiting for a message")
}

func (c *client) view() view {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st
}

func (c *client) waitView(what string, ok func(view) bool) view {
	c.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if v := c.view(); ok(v) {
			return v
		}
		time.Sleep(2 * time.Millisecond)
	}
	c.t.Fatalf("timed out waiting for %s", what)
	return view{}
}

func (e *env) presenter() *client {
	h := http.Header{}
	h.Set("X-Forwarded-Preferred-Username", "host")
	return e.dial("/presenter/ws", 0, h)
}

type phone struct {
	*client
	name string
}

// seat joins teams×perTeam phones, the first of each team creating it.
func (e *env) seat(teams, perTeam int, uplink func(i int) time.Duration) ([]*phone, []string) {
	e.t.Helper()
	var phones []*phone
	var teamIDs []string
	for k := range teams {
		for j := range perTeam {
			i := k*perTeam + j
			p := &phone{client: e.dial("/ws", uplink(i), nil), name: fmt.Sprintf("Player %02d", i)}
			p.mustDo(map[string]any{"type": "join", "name": p.name})
			if j == 0 {
				p.mustDo(map[string]any{"type": "createTeam", "name": fmt.Sprintf("Team %d", k)})
				v := p.waitView("own team", func(v view) bool { return v.Me != nil && v.Me.TeamID != "" })
				teamIDs = append(teamIDs, v.Me.TeamID)
			} else {
				p.mustDo(map[string]any{"type": "joinTeam", "teamId": teamIDs[k]})
			}
			phones = append(phones, p)
		}
	}
	return phones, teamIDs
}

func firstPlainClue(g *game.Game) string {
	var id string
	g.Read(func(s *game.State) { id = s.Rounds[0].Categories[1].Clues[0].ID })
	return id
}

// Twenty-four phones on six teams, each with its own Wi-Fi delay, all buzz.
// Every team ends up in the buzz order exactly once, ordered by how fast its
// quickest player reacted, not by whose phone has the best connection.
func TestTwentyFourPhonesBuzz(t *testing.T) {
	const teams, perTeam = 6, 4
	e := newEnv(t, game.DefaultSettings())
	// Uplink delays up to 120ms, unrelated to reaction speed.
	uplink := func(i int) time.Duration { return time.Duration((i*37)%121) * time.Millisecond }
	phones, teamIDs := e.seat(teams, perTeam, uplink)
	host := e.presenter()

	// Reaction times: team k's quickest player reacts in 60+30*rank(k) ms,
	// where rank is a shuffled order, and teammates are slower.
	rankOf := []int{3, 0, 5, 1, 4, 2}
	reaction := func(i int) time.Duration {
		k, j := i/perTeam, i%perTeam
		return time.Duration(60+30*rankOf[k]+45*j) * time.Millisecond
	}
	var wg sync.WaitGroup
	results := armBuzzers(phones, reaction, &wg)
	// Let every phone's first ping measure its round trip.
	time.Sleep(300 * time.Millisecond)
	clue := firstPlainClue(e.g)
	host.mustDo(map[string]any{"type": "selectClue", "clueId": clue})
	host.mustDo(map[string]any{"type": "openBuzzers", "clueId": clue})
	wg.Wait()

	accepted, duplicate := countResults(t, results)
	if accepted != teams || duplicate != teams*(perTeam-1) {
		t.Fatalf("accepted %d duplicate %d, want %d and %d", accepted, duplicate, teams, teams*(perTeam-1))
	}

	want := append([]string(nil), teamIDs...)
	sort.Slice(want, func(a, b int) bool { return rankOf[indexOf(teamIDs, want[a])] < rankOf[indexOf(teamIDs, want[b])] })
	v := host.waitView("answering team and full queue", func(v view) bool {
		return v.Clue != nil && v.Clue.Answering != nil && len(v.Clue.Queue) == teams-1
	})
	got := []string{v.Clue.Answering.ID}
	for _, q := range v.Clue.Queue {
		got = append(got, q.ID)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("buzz order %v, want %v", names(v, got), names(v, want))
	}

	checkPhonesAgree(t, phones, want[0])

	// Wrong: the next team in the order answers.
	host.mustDo(map[string]any{"type": "judge", "clueId": clue, "teamId": want[0], "outcome": "incorrect"})
	host.waitView("second team answering", func(v view) bool {
		return v.Clue != nil && v.Clue.Answering != nil && v.Clue.Answering.ID == want[1]
	})
	// A second presenter repeating the same judgment is refused.
	if r := host.do(map[string]any{"type": "judge", "clueId": clue, "teamId": want[0], "outcome": "incorrect"}); r["type"] != "error" {
		t.Fatalf("stale judgment: %v", r)
	}
}

func indexOf(xs []string, x string) int {
	for i, y := range xs {
		if y == x {
			return i
		}
	}
	return -1
}

func names(v view, ids []string) []string {
	var out []string
	for _, id := range ids {
		for _, t := range v.Teams {
			if t.ID == id {
				out = append(out, t.Name)
			}
		}
	}
	return out
}

// Without compensation, arrival order decides.
// armBuzzers makes each phone buzz once, reaction(i) after it sees the
// buzzers open, and collects the results by phone.
func armBuzzers(phones []*phone, reaction func(int) time.Duration, wg *sync.WaitGroup) *sync.Map {
	var results sync.Map
	for i, p := range phones {
		wg.Add(1)
		var once sync.Once
		p.mu.Lock()
		p.onView = func(v view, at time.Time) {
			if v.Clue == nil || !v.Clue.BuzzersOpen {
				return
			}
			seq := v.Clue.OpenSeq
			once.Do(func() {
				go func() {
					defer wg.Done()
					time.Sleep(time.Until(at.Add(reaction(i))))
					r := p.do(map[string]any{"type": "buzz", "openSeq": seq, "reactionMs": float64(time.Since(at)) / float64(time.Millisecond)})
					results.Store(i, r["result"])
				}()
			})
		}
		p.mu.Unlock()
	}
	return &results
}

func countResults(t *testing.T, results *sync.Map) (accepted, duplicate int) {
	t.Helper()
	results.Range(func(_, v any) bool {
		switch v {
		case game.BuzzAccepted:
			accepted++
		case game.BuzzDuplicate:
			duplicate++
		default:
			t.Errorf("unexpected buzz result %v", v)
		}
		return true
	})
	return accepted, duplicate
}

// checkPhonesAgree checks every phone sees team answering, without the answer.
func checkPhonesAgree(t *testing.T, phones []*phone, team string) {
	t.Helper()
	for i, p := range phones {
		pv := p.waitView("phone sees answering team", func(v view) bool { return v.Clue != nil && v.Clue.Answering != nil })
		if pv.Clue.Answering.ID != team {
			t.Errorf("phone %d sees %s answering", i, pv.Clue.Answering.ID)
		}
		if pv.Clue.Answer != "" {
			t.Errorf("phone %d was sent the answer", i)
		}
	}
}

func TestArrivalOrderWithoutCompensation(t *testing.T) {
	st := game.DefaultSettings()
	st.Compensate = false
	st.SettleMs = 0
	e := newEnv(t, st)
	phones, teamIDs := e.seat(3, 1, func(int) time.Duration { return 0 })
	host := e.presenter()
	clue := firstPlainClue(e.g)
	host.mustDo(map[string]any{"type": "selectClue", "clueId": clue})
	host.mustDo(map[string]any{"type": "openBuzzers", "clueId": clue})
	seq := phones[0].waitView("open", func(v view) bool { return v.Clue != nil && v.Clue.BuzzersOpen }).Clue.OpenSeq
	for _, i := range []int{2, 0, 1} {
		// Claims a fast reaction, but arrival order is all that counts.
		if r := phones[i].do(map[string]any{"type": "buzz", "openSeq": seq, "reactionMs": float64(10 - i)}); r["result"] != game.BuzzAccepted {
			t.Fatalf("buzz %d: %v", i, r)
		}
	}
	v := host.waitView("queue", func(v view) bool { return v.Clue != nil && v.Clue.Answering != nil && len(v.Clue.Queue) == 2 })
	if v.Clue.Answering.ID != teamIDs[2] || v.Clue.Queue[0].ID != teamIDs[0] || v.Clue.Queue[1].ID != teamIDs[1] {
		t.Fatalf("order %s %v", v.Clue.Answering.ID, v.Clue.Queue)
	}
}

// Buzzing before the buzzers open is penalised, for that player only.
func TestEarlyBuzzOverWebSocket(t *testing.T) {
	st := game.DefaultSettings()
	st.EarlyPenaltyMs = 400
	e := newEnv(t, st)
	phones, _ := e.seat(3, 2, func(int) time.Duration { return 0 })
	host := e.presenter()
	clue := firstPlainClue(e.g)
	host.mustDo(map[string]any{"type": "selectClue", "clueId": clue})
	for _, i := range []int{0, 2} {
		if r := phones[i].do(map[string]any{"type": "buzz", "openSeq": 0, "reactionMs": 0}); r["result"] != game.BuzzEarly {
			t.Fatalf("early buzz %d: %v", i, r)
		}
		phones[i].waitMsg(func(m map[string]any) bool { return m["type"] == "toast" && m["kind"] == "early" })
	}
	host.mustDo(map[string]any{"type": "openBuzzers", "clueId": clue})
	seq := phones[0].waitView("open", func(v view) bool { return v.Clue != nil && v.Clue.BuzzersOpen }).Clue.OpenSeq
	if r := phones[0].do(map[string]any{"type": "buzz", "openSeq": seq, "reactionMs": 5}); r["result"] != game.BuzzPenalty {
		t.Fatalf("buzz in penalty: %v", r)
	}
	// Player 0's teammate is fine.
	if r := phones[1].do(map[string]any{"type": "buzz", "openSeq": seq, "reactionMs": 5}); r["result"] != game.BuzzAccepted {
		t.Fatalf("teammate: %v", r)
	}
	time.Sleep(450 * time.Millisecond)
	if r := phones[2].do(map[string]any{"type": "buzz", "openSeq": seq, "reactionMs": 5}); r["result"] != game.BuzzAccepted {
		t.Fatalf("after the penalty: %v", r)
	}
	// Someone with no team can't buzz at all.
	loner := &phone{client: e.dial("/ws", 0, nil)}
	loner.mustDo(map[string]any{"type": "join", "name": "Loner"})
	if r := loner.do(map[string]any{"type": "buzz", "openSeq": seq, "reactionMs": 5}); r["result"] != game.BuzzNoTeam {
		t.Fatalf("no team: %v", r)
	}
}

func TestClaimSignsOutOldDevice(t *testing.T) {
	e := newEnv(t, game.DefaultSettings())
	old := e.dial("/ws", 0, nil)
	old.mustDo(map[string]any{"type": "join", "name": "Ana"})
	fresh := e.dial("/ws", 0, nil)
	if r := fresh.do(map[string]any{"type": "join", "name": "ana"}); r["type"] != "nameTaken" || r["name"] != "Ana" {
		t.Fatalf("join with a taken name: %v", r)
	}
	r := fresh.do(map[string]any{"type": "claim", "name": "ana"})
	if r["type"] != "token" {
		t.Fatalf("claim: %v", r)
	}
	old.waitMsg(func(m map[string]any) bool { return m["type"] == "signedOut" })
	old.waitView("signed out", func(v view) bool { return v.Me == nil })
	// The new device resumes with its token after a reconnect.
	again := e.dial("/ws", 0, nil)
	again.sendRaw(map[string]any{"type": "hello", "token": r["token"]})
	again.waitView("resumed", func(v view) bool { return v.Me != nil && v.Me.ID == r["playerId"] })
}

// fetch makes a request and returns the status and the whole body.
func fetch(t *testing.T, method, url, contentType string, body io.Reader, header http.Header) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

func TestPresenterRoutesAreNotPublic(t *testing.T) {
	e := newEnv(t, game.DefaultSettings())
	for _, p := range []string{"/presenter", "/presenter/ws", "/presenter/api/board"} {
		if code, _ := fetch(t, http.MethodGet, e.public.URL+p, "", nil, nil); code != http.StatusNotFound {
			t.Errorf("public %s: %d, want 404", p, code)
		}
	}
	if code, _ := fetch(t, http.MethodGet, e.admin.URL+"/presenter", "", nil, nil); code != http.StatusOK {
		t.Errorf("admin /presenter: %d", code)
	}
}

func TestTVNeverGetsTheAnswerEarly(t *testing.T) {
	e := newEnv(t, game.DefaultSettings())
	tv := e.dial("/ws?role=tv", 0, nil)
	host := e.presenter()
	clue := firstPlainClue(e.g)
	host.mustDo(map[string]any{"type": "selectClue", "clueId": clue})
	tv.waitView("clue up", func(v view) bool { return v.Clue != nil })
	if tv.view().Clue.Answer != "" {
		t.Fatal("TV got the answer before the reveal")
	}
	// TVs can't act.
	tv.sendRaw(map[string]any{"type": "join", "name": "Sneaky TV"})
	host.mustDo(map[string]any{"type": "reveal", "revealed": true})
	tv.waitView("answer revealed", func(v view) bool { return v.Clue != nil && v.Clue.Answer != "" })
	e.g.Read(func(s *game.State) {
		if len(s.Players) != 0 {
			t.Error("the TV joined as a player")
		}
	})
}

func TestUploadAndRangeRequest(t *testing.T) {
	e := newEnv(t, game.DefaultSettings())
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "clip.mp4")
	payload := append([]byte("\x00\x00\x00\x18ftypmp42"), bytes.Repeat([]byte("x"), 2000)...)
	_, _ = fw.Write(payload)
	_ = mw.Close()
	code, b := fetch(t, http.MethodPost, e.admin.URL+"/presenter/api/media", mw.FormDataContentType(), &body, nil)
	var out struct {
		Media []game.Media `json:"media"`
	}
	_ = json.Unmarshal(b, &out)
	if code != http.StatusOK || len(out.Media) != 1 || out.Media[0].Kind != "video" {
		t.Fatalf("upload: %d %+v", code, out)
	}
	code, b = fetch(t, http.MethodGet, e.public.URL+"/media/"+out.Media[0].ID, "", nil, http.Header{"Range": {"bytes=0-9"}})
	if code != http.StatusPartialContent || !bytes.Equal(b, payload[:10]) {
		t.Fatalf("range: %d %q", code, b)
	}
	// Not an image, video or audio file.
	body.Reset()
	mw = multipart.NewWriter(&body)
	fw, _ = mw.CreateFormFile("file", "evil.html")
	_, _ = fw.Write([]byte("<html><script>alert(1)</script>"))
	_ = mw.Close()
	if code, _ = fetch(t, http.MethodPost, e.admin.URL+"/presenter/api/media", mw.FormDataContentType(), &body, nil); code != http.StatusBadRequest {
		t.Fatalf("html upload: %d", code)
	}
	// Too large.
	body.Reset()
	mw = multipart.NewWriter(&body)
	fw, _ = mw.CreateFormFile("file", "big.png")
	_, _ = fw.Write(bytes.Repeat([]byte("x"), 2<<20))
	_ = mw.Close()
	if code, _ = fetch(t, http.MethodPost, e.admin.URL+"/presenter/api/media", mw.FormDataContentType(), &body, nil); code != http.StatusBadRequest {
		t.Fatalf("oversized upload: %d", code)
	}
}

func TestQRCode(t *testing.T) {
	e := newEnv(t, game.DefaultSettings())
	_, b := fetch(t, http.MethodGet, e.public.URL+"/join-qr.svg", "", nil, nil)
	if !strings.HasPrefix(string(b), "<svg") {
		t.Fatalf("not an SVG: %.40s", b)
	}
}
