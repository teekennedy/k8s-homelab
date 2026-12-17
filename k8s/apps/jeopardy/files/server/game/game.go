package game

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
)

// UserError is a refusal worth showing to whoever asked, such as "that team
// is full". Anything else is a bug.
type UserError string

func (e UserError) Error() string { return string(e) }

// UserMessage is the text to show; see server's userMessage.
func (e UserError) UserMessage() string { return string(e) }

func userErr(format string, args ...any) error { return UserError(fmt.Sprintf(format, args...)) }

// Event is something that happened once, as opposed to state: a sound for the
// TV, a message for one player, or a device that must disconnect.
type Event struct {
	Type string `json:"type"` // sound, toast, signedOut, reloadTV
	// For sound: the slot.
	Sound string `json:"sound,omitempty"`
	// Only these get it. Empty means every connection of Role.
	PlayerID string `json:"-"`
	// tv, contestant, presenter, or empty for everyone.
	Role string `json:"-"`
	Text string `json:"text,omitempty"`
	Kind string `json:"kind,omitempty"`
}

// Game is the one game this server runs.
type Game struct {
	mu     sync.Mutex
	s      *State
	clock  Clock
	notify func([]Event)

	settleTimer Timer
	windowTimer Timer
	finalTimer  Timer

	saveMu  sync.Mutex
	dirty   bool
	changed chan struct{}
}

// New wraps a loaded or new state. notify is called, outside the lock, after
// every change.
func New(s *State, clock Clock, notify func([]Event)) *Game {
	if s == nil {
		s = NewState()
	}
	normalize(s)
	g := &Game{s: s, clock: clock, notify: notify, changed: make(chan struct{}, 1)}
	return g
}

// SetNotify replaces the change callback.
func (g *Game) SetNotify(f func([]Event)) {
	g.mu.Lock()
	g.notify = f
	g.mu.Unlock()
}

// NewState is an empty game with the demo board.
func NewState() *State {
	s := &State{
		Settings: DefaultSettings(),
		Title:    "Jeopardy!",
		Screen:   ScreenLobby,
		Rounds:   DemoRounds(),
		Media:    map[string]Media{},
		Sounds:   map[string]string{},
	}
	return s
}

// normalize repairs a state read from disk: it never resumes with buzzers
// open or a timer running, since the timers did not survive the restart.
func normalize(s *State) {
	if s.Media == nil {
		s.Media = map[string]Media{}
	}
	if s.Sounds == nil {
		s.Sounds = map[string]string{}
	}
	if s.Screen == "" {
		s.Screen = ScreenLobby
	}
	if s.Settings.MaxTeams <= 0 {
		s.Settings.MaxTeams = DefaultSettings().MaxTeams
	}
	if s.CurrentRound >= len(s.Rounds) {
		s.CurrentRound = 0
	}
	for _, p := range s.Players {
		if p.TeamID != "" && findTeam(s, p.TeamID) == nil {
			p.TeamID = ""
		}
	}
	normalizeActive(s)
	normalizeFinal(s.Final)
}

// normalizeFinal locks responses if the timer was running.
func normalizeFinal(f *FinalState) {
	if f == nil {
		return
	}
	if f.Teams == nil {
		f.Teams = map[string]*FinalTeam{}
	}
	if f.Phase == FinalClueUp && !f.Deadline.IsZero() {
		f.Phase = FinalLocked
	}
	f.Deadline = time.Time{}
}

// normalizeActive closes the buzzers and settles a settle window that was
// cut short.
func normalizeActive(s *State) {
	a := s.Active
	if a == nil {
		return
	}
	if _, _, _, ok := locateClue(s, a.ClueID); !ok {
		s.Active = nil
		return
	}
	a.BuzzersOpen = false
	a.Deadline = time.Time{}
	if !a.Settling {
		return
	}
	a.Settling = false
	if a.Answering == "" && len(a.Queue) > 0 {
		a.Answering, a.Queue = a.Queue[0], a.Queue[1:]
	}
}

// change runs f under the lock. On success the version is bumped, the state
// is marked for saving and notify gets f's events.
func (g *Game) change(f func(s *State) ([]Event, error)) error {
	g.mu.Lock()
	evs, err := f(g.s)
	if err != nil {
		g.mu.Unlock()
		return err
	}
	g.s.Version++
	notify := g.notify
	g.mu.Unlock()
	g.markDirty()
	if notify != nil {
		notify(evs)
	}
	return nil
}

// emit sends events that change no state.
func (g *Game) emit(evs ...Event) {
	g.mu.Lock()
	notify := g.notify
	g.mu.Unlock()
	if notify != nil && len(evs) > 0 {
		notify(evs)
	}
}

// Read runs f with the state locked. f must not keep or change it.
func (g *Game) Read(f func(s *State)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g.s)
}

// Version is the state's version.
func (g *Game) Version() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.s.Version
}

// Now is the game clock's time.
func (g *Game) Now() time.Time { return g.clock.Now() }

func (g *Game) logf(s *State, by, format string, args ...any) {
	s.Log = append(s.Log, LogEntry{At: g.clock.Now(), By: by, Text: fmt.Sprintf(format, args...)})
	if len(s.Log) > maxLog {
		s.Log = append([]LogEntry(nil), s.Log[len(s.Log)-maxLog:]...)
	}
}

// --- persistence hooks ------------------------------------------------------

func (g *Game) markDirty() {
	g.saveMu.Lock()
	g.dirty = true
	g.saveMu.Unlock()
	select {
	case g.changed <- struct{}{}:
	default:
	}
}

// Changed is signalled after a change that needs saving.
func (g *Game) Changed() <-chan struct{} { return g.changed }

// TakeSnapshot returns the state as JSON if it changed since the last call.
func (g *Game) TakeSnapshot(force bool) ([]byte, bool, error) {
	g.saveMu.Lock()
	dirty := g.dirty
	g.dirty = false
	g.saveMu.Unlock()
	if !dirty && !force {
		return nil, false, nil
	}
	g.mu.Lock()
	b, err := json.MarshalIndent(g.s, "", " ")
	g.mu.Unlock()
	if err != nil {
		g.markDirty()
		return nil, false, fmt.Errorf("encode state: %w", err)
	}
	return b, true, nil
}

// --- lookups ----------------------------------------------------------------

func findTeam(s *State, id string) *Team {
	for _, t := range s.Teams {
		if t.ID == id {
			return t
		}
	}
	return nil
}

func findPlayer(s *State, id string) *Player {
	for _, p := range s.Players {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func findPlayerByName(s *State, name string) *Player {
	k := nameKey(name)
	for _, p := range s.Players {
		if nameKey(p.Name) == k {
			return p
		}
	}
	return nil
}

func findPlayerByToken(s *State, token string) *Player {
	if token == "" {
		return nil
	}
	h := hashToken(token)
	for _, p := range s.Players {
		for _, th := range p.TokenHash {
			if th == h {
				return p
			}
		}
	}
	return nil
}

func teamName(s *State, id string) string {
	if t := findTeam(s, id); t != nil {
		return t.Name
	}
	return "?"
}

func locateClue(s *State, clueID string) (int, int, int, bool) {
	for ri := range s.Rounds {
		for ci := range s.Rounds[ri].Categories {
			for qi := range s.Rounds[ri].Categories[ci].Clues {
				if s.Rounds[ri].Categories[ci].Clues[qi].ID == clueID {
					return ri, ci, qi, true
				}
			}
		}
	}
	return 0, 0, 0, false
}

func activeClue(s *State) *Clue {
	a := s.Active
	if a == nil {
		return nil
	}
	ri, ci, qi, ok := locateClue(s, a.ClueID)
	if !ok {
		return nil
	}
	return &s.Rounds[ri].Categories[ci].Clues[qi]
}

// Scores sums the ledger per team.
func Scores(s *State) map[string]int {
	m := map[string]int{}
	for _, t := range s.Teams {
		m[t.ID] = 0
	}
	for _, e := range s.Ledger {
		m[e.TeamID] += e.Delta
	}
	return m
}

func teamMembers(s *State, teamID string) []*Player {
	var ps []*Player
	for _, p := range s.Players {
		if p.TeamID == teamID {
			ps = append(ps, p)
		}
	}
	return ps
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func remove(xs []string, x string) []string {
	out := xs[:0:0]
	for _, y := range xs {
		if y != x {
			out = append(out, y)
		}
	}
	return out
}

// --- names and ids ----------------------------------------------------------

const maxNameLen = 24

// CleanName trims and collapses whitespace and drops control characters.
func CleanName(name string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.TrimSpace(name) {
		switch {
		case unicode.IsSpace(r):
			space = true
			continue
		case unicode.IsControl(r):
			continue
		}
		if space && b.Len() > 0 {
			b.WriteRune(' ')
		}
		space = false
		b.WriteRune(r)
	}
	out := []rune(b.String())
	if len(out) > maxNameLen {
		out = out[:maxNameLen]
	}
	return strings.TrimSpace(string(out))
}

// nameKey is what makes two names the same: "Tom " and "tom" collide.
func nameKey(name string) string { return strings.ToLower(CleanName(name)) }

// NewID is a short random identifier.
func NewID() string { return randHex(6) }

// NewToken is a device secret.
func NewToken() string { return randHex(24) }

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}
