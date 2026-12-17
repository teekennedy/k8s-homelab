package game

import (
	"fmt"
	"slices"
	"strings"
)

// BoardDoc is the board as the editor and export see it: content only, no
// played or revealed state.
type BoardDoc struct {
	Title  string  `json:"title"`
	Rounds []Round `json:"rounds"`
}

// Board returns the board for the editor or an export.
func (g *Game) Board() BoardDoc {
	g.mu.Lock()
	defer g.mu.Unlock()
	return BoardDoc{Title: g.s.Title, Rounds: stripRuntime(g.s.Rounds)}
}

func stripRuntime(rounds []Round) []Round {
	out := cloneRounds(rounds)
	for ri := range out {
		for ci := range out[ri].Categories {
			out[ri].Categories[ci].Revealed = false
			for qi := range out[ri].Categories[ci].Clues {
				out[ri].Categories[ci].Clues[qi].Played = false
			}
		}
	}
	return out
}

func cloneRounds(rounds []Round) []Round {
	out := make([]Round, len(rounds))
	for ri, r := range rounds {
		out[ri] = r
		out[ri].Categories = make([]Category, len(r.Categories))
		for ci, c := range r.Categories {
			out[ri].Categories[ci] = c
			out[ri].Categories[ci].Clues = make([]Clue, len(c.Clues))
			for qi, q := range c.Clues {
				q.Examples = slices.Clone(q.Examples)
				out[ri].Categories[ci].Clues[qi] = q
			}
		}
		if r.Final != nil {
			f := *r.Final
			out[ri].Final = &f
		}
	}
	return out
}

// SetBoard replaces the board's content, keeping which squares are played
// and which categories are revealed. Unknown media are dropped; the count is
// returned so the editor can say so.
func (g *Game) SetBoard(by string, doc BoardDoc) (droppedMedia int, err error) {
	rounds := cloneRounds(doc.Rounds)
	err = g.change(func(s *State) ([]Event, error) {
		if len(rounds) == 0 {
			return nil, userErr("The game needs at least one round.")
		}
		f := newBoardFixer(s)
		for ri := range rounds {
			if err := f.round(ri, &rounds[ri]); err != nil {
				return nil, err
			}
		}
		droppedMedia = f.dropped
		if err := relocateActive(s.Active, rounds); err != nil {
			return nil, err
		}
		applyBoard(s, rounds, doc.Title)
		g.logf(s, by, "edited the board")
		return nil, nil
	})
	return droppedMedia, err
}

// forEachClue calls f with every board clue, and where it is.
func forEachClue(rounds []Round, f func(ri, ci, qi int, c *Category, q *Clue)) {
	for ri := range rounds {
		for ci := range rounds[ri].Categories {
			c := &rounds[ri].Categories[ci]
			for qi := range c.Clues {
				f(ri, ci, qi, c, &c.Clues[qi])
			}
		}
	}
}

// boardFixer makes an edited board valid against the current state.
type boardFixer struct {
	s       *State
	played  map[string]bool
	shown   map[string]bool
	seen    map[string]bool
	dropped int
}

func newBoardFixer(s *State) *boardFixer {
	f := &boardFixer{s: s, played: map[string]bool{}, shown: map[string]bool{}, seen: map[string]bool{}}
	for _, r := range s.Rounds {
		for _, c := range r.Categories {
			f.shown[c.ID] = c.Revealed
		}
	}
	forEachClue(s.Rounds, func(_, _, _ int, _ *Category, q *Clue) { f.played[q.ID] = q.Played })
	return f
}

// id keeps an ID unless it is empty or already used.
func (f *boardFixer) id(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || f.seen[id] {
		id = NewID()
	}
	f.seen[id] = true
	return id
}

// media clears a reference to a file that doesn't exist.
func (f *boardFixer) media(id *string) {
	if *id == "" {
		return
	}
	if _, ok := f.s.Media[*id]; !ok {
		*id = ""
		f.dropped++
	}
}

func (f *boardFixer) round(ri int, r *Round) error {
	r.ID = f.id(r.ID)
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		r.Name = fmt.Sprintf("Round %d", ri+1)
	}
	switch r.Kind {
	case KindFinal:
		r.Categories = nil
		if r.Final == nil {
			r.Final = &FinalClue{}
		}
		f.media(&r.Final.MediaID)
	case KindBoard, "":
		r.Kind = KindBoard
		r.Final = nil
		for ci := range r.Categories {
			f.category(&r.Categories[ci])
		}
	default:
		return userErr("Unknown round kind %q.", r.Kind)
	}
	return nil
}

func (f *boardFixer) category(c *Category) {
	c.ID = f.id(c.ID)
	c.Revealed = f.shown[c.ID]
	for qi := range c.Clues {
		q := &c.Clues[qi]
		q.ID = f.id(q.ID)
		q.Played = f.played[q.ID]
		f.media(&q.MediaID)
		f.media(&q.IntroMediaID)
		for ei := range q.Examples {
			f.media(&q.Examples[ei].MediaID)
		}
	}
}

// relocateActive points the clue that's up at its place on the new board.
func relocateActive(a *ActiveClue, rounds []Round) error {
	if a == nil {
		return nil
	}
	found := false
	forEachClue(rounds, func(ri, ci, qi int, _ *Category, q *Clue) {
		if q.ID != a.ClueID {
			return
		}
		a.RoundIdx, a.CatIdx, a.ClueIdx = ri, ci, qi
		found = true
		if a.Example >= max(len(q.Examples), 1) {
			a.Example = 0
		}
	})
	if !found {
		return userErr("The clue that's up was removed; finish it first.")
	}
	return nil
}

func applyBoard(s *State, rounds []Round, title string) {
	s.Rounds = rounds
	if title != "" {
		s.Title = title
	}
	if s.CurrentRound >= len(rounds) {
		s.CurrentRound = len(rounds) - 1
	}
	if s.Final != nil && (s.Final.RoundIdx >= len(rounds) || rounds[s.Final.RoundIdx].Kind != KindFinal) {
		s.Final = nil
		if s.Screen == ScreenFinal {
			s.Screen = ScreenLobby
		}
	}
}

// NewGame clears scores, the board's progress and Final Jeopardy. Without
// keepPlayers it also removes every player and team.
func (g *Game) NewGame(by string, keepPlayers bool) error {
	return g.change(func(s *State) ([]Event, error) {
		g.stopTimers()
		if g.finalTimer != nil {
			g.finalTimer.Stop()
			g.finalTimer = nil
		}
		s.Rounds = stripRuntime(s.Rounds)
		s.Ledger = nil
		s.Active = nil
		s.Final = nil
		s.ControlTeam = ""
		s.CurrentRound = 0
		s.Screen = ScreenLobby
		evs := []Event(nil)
		if !keepPlayers {
			s.Players = nil
			s.Teams = nil
			evs = append(evs, Event{Type: EventRevalidate})
		}
		g.logf(s, by, "started a new game")
		return evs, nil
	})
}

// --- media -----------------------------------------------------------------------

// AddMedia records an uploaded file.
func (g *Game) AddMedia(by string, m Media) error {
	return g.change(func(s *State) ([]Event, error) {
		s.Media[m.ID] = m
		g.logf(s, by, "uploaded %s", m.Name)
		return nil, nil
	})
}

// MediaUses lists where a file is used.
func MediaUses(s *State, id string) []string {
	var uses []string
	for _, r := range s.Rounds {
		if r.Final != nil && r.Final.MediaID == id {
			uses = append(uses, r.Name+": Final")
		}
	}
	forEachClue(s.Rounds, func(ri, _, _ int, c *Category, q *Clue) {
		if clueUses(q, id) {
			uses = append(uses, fmt.Sprintf("%s: %s %d", s.Rounds[ri].Name, c.Name, q.Value))
		}
	})
	for slot, mid := range s.Sounds {
		if mid == id {
			uses = append(uses, "sound "+slot)
		}
	}
	return uses
}

func clueUses(q *Clue, id string) bool {
	if q.MediaID == id || q.IntroMediaID == id {
		return true
	}
	for _, e := range q.Examples {
		if e.MediaID == id {
			return true
		}
	}
	return false
}

// DeleteMedia forgets a file that nothing uses. The caller removes the bytes.
func (g *Game) DeleteMedia(by, id string) error {
	return g.change(func(s *State) ([]Event, error) {
		m, ok := s.Media[id]
		if !ok {
			return nil, userErr("No such file.")
		}
		if uses := MediaUses(s, id); len(uses) > 0 {
			return nil, userErr("%s is still used by %s.", m.Name, strings.Join(uses, ", "))
		}
		delete(s.Media, id)
		g.logf(s, by, "deleted %s", m.Name)
		return nil, nil
	})
}

// MediaByID returns a file's record.
func (g *Game) MediaByID(id string) (Media, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	m, ok := g.s.Media[id]
	return m, ok
}

// SetSound replaces a built-in sound with an uploaded one, or restores the
// built-in one with an empty mediaID.
func (g *Game) SetSound(by, slot, mediaID string) error {
	return g.change(func(s *State) ([]Event, error) {
		if !slices.Contains(SoundSlots, slot) {
			return nil, userErr("Unknown sound.")
		}
		if mediaID == "" {
			delete(s.Sounds, slot)
			return nil, nil
		}
		m, ok := s.Media[mediaID]
		if !ok || (m.Kind != "audio" && m.Kind != "video") {
			return nil, userErr("Pick an audio file.")
		}
		s.Sounds[slot] = mediaID
		return nil, nil
	})
}

// PlaySound plays a sound on the TVs, for the presenter's sound board.
func (g *Game) PlaySound(slot string) error {
	if !slices.Contains(SoundSlots, slot) && slot != "stop" {
		return userErr("Unknown sound.")
	}
	g.emit(Event{Type: "sound", Sound: slot, Role: "tv"})
	return nil
}

// ReloadTVs makes every TV reload its page.
func (g *Game) ReloadTVs() { g.emit(Event{Type: "reloadTV", Role: "tv"}) }
