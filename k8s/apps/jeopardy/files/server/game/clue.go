package game

import (
	"math"
	"time"
)

// Buzz results, as told to the phone that buzzed.
const (
	BuzzAccepted  = "accepted"
	BuzzEarly     = "early"
	BuzzPenalty   = "penalty"
	BuzzLockedOut = "lockedOut"
	BuzzDuplicate = "duplicate"
	BuzzClosed    = "closed"
	BuzzNoTeam    = "noTeam"
)

const maxBuzzLog = 500

// --- board -------------------------------------------------------------------

// SetRound switches the board to another round and plays the board fill.
func (g *Game) SetRound(by string, idx int) error {
	return g.change(func(s *State) ([]Event, error) {
		if idx < 0 || idx >= len(s.Rounds) {
			return nil, userErr("No such round.")
		}
		if s.Active != nil {
			return nil, userErr("Finish or cancel the clue first.")
		}
		s.CurrentRound = idx
		g.logf(s, by, "switched to %s", s.Rounds[idx].Name)
		if s.Rounds[idx].Kind == KindFinal {
			g.startFinal(s)
			return nil, nil
		}
		s.Screen = ScreenBoard
		return []Event{{Type: "sound", Sound: "boardFill", Role: "tv"}}, nil
	})
}

// SetScreen chooses what the TV shows when no clue is active.
func (g *Game) SetScreen(by, screen string) error {
	return g.change(func(s *State) ([]Event, error) {
		switch screen {
		case ScreenLobby, ScreenResults:
		case ScreenBoard:
			if len(s.Rounds) == 0 || s.Rounds[s.CurrentRound].Kind != KindBoard {
				return nil, userErr("The current round has no board.")
			}
		case ScreenFinal:
			if len(s.Rounds) == 0 || s.Rounds[s.CurrentRound].Kind != KindFinal {
				return nil, userErr("Switch to the Final round first.")
			}
			g.startFinal(s)
		default:
			return nil, userErr("Unknown screen.")
		}
		s.Screen = screen
		var evs []Event
		if screen == ScreenBoard {
			evs = append(evs, Event{Type: "sound", Sound: "boardFill", Role: "tv"})
		}
		return evs, nil
	})
}

// RevealCategory shows or hides a category's name on the board.
func (g *Game) RevealCategory(by string, roundIdx, catIdx int, revealed bool) error {
	return g.change(func(s *State) ([]Event, error) {
		if roundIdx < 0 || roundIdx >= len(s.Rounds) || catIdx < 0 || catIdx >= len(s.Rounds[roundIdx].Categories) {
			return nil, userErr("No such category.")
		}
		c := &s.Rounds[roundIdx].Categories[catIdx]
		if c.Revealed == revealed {
			return nil, nil
		}
		c.Revealed = revealed
		if !revealed {
			return nil, nil
		}
		g.logf(s, by, "revealed category %s", c.Name)
		return []Event{{Type: "sound", Sound: "category", Role: "tv"}}, nil
	})
}

// SetPlayed marks a square as played (blank) or not.
func (g *Game) SetPlayed(by, clueID string, played bool) error {
	return g.change(func(s *State) ([]Event, error) {
		ri, ci, qi, ok := locateClue(s, clueID)
		if !ok {
			return nil, userErr("No such clue.")
		}
		s.Rounds[ri].Categories[ci].Clues[qi].Played = played
		return nil, nil
	})
}

// ResetRound unplays every clue and hides every category of a round.
func (g *Game) ResetRound(by string, roundIdx int) error {
	return g.change(func(s *State) ([]Event, error) {
		if roundIdx < 0 || roundIdx >= len(s.Rounds) {
			return nil, userErr("No such round.")
		}
		if s.Active != nil && s.Active.RoundIdx == roundIdx {
			return nil, userErr("Finish or cancel the clue first.")
		}
		r := &s.Rounds[roundIdx]
		for ci := range r.Categories {
			r.Categories[ci].Revealed = false
			for qi := range r.Categories[ci].Clues {
				r.Categories[ci].Clues[qi].Played = false
			}
		}
		if s.Final != nil && s.Final.RoundIdx == roundIdx {
			s.Final = nil
		}
		g.logf(s, by, "reset %s", r.Name)
		return nil, nil
	})
}

// --- selecting a clue ------------------------------------------------------------

// SelectClue puts a clue on screen with the buzzers closed.
func (g *Game) SelectClue(by, clueID string) error {
	return g.change(func(s *State) ([]Event, error) {
		if s.Active != nil {
			return nil, userErr("Another clue is already up.")
		}
		ri, ci, qi, ok := locateClue(s, clueID)
		if !ok {
			return nil, userErr("No such clue.")
		}
		clue := s.Rounds[ri].Categories[ci].Clues[qi]
		s.CurrentRound = ri
		a := &ActiveClue{ClueID: clueID, RoundIdx: ri, CatIdx: ci, ClueIdx: qi, Stage: StagePlay, Penalties: map[string]time.Time{}}
		var evs []Event
		if clue.DailyDouble {
			a.Stage = StageDailyDouble
			a.DD = &DailyDouble{}
			if findTeam(s, s.ControlTeam) != nil {
				a.DD.TeamID = s.ControlTeam
			}
			evs = append(evs, Event{Type: "sound", Sound: "dailyDouble", Role: "tv"})
		}
		s.Active = a
		g.logf(s, by, "selected %s for %d", s.Rounds[ri].Categories[ci].Name, clue.Value)
		return evs, nil
	})
}

// MaxDailyDoubleWager is the larger of the team's score and the round's top value.
func MaxDailyDoubleWager(s *State, teamID string) int {
	top := 0
	if a := s.Active; a != nil && a.RoundIdx < len(s.Rounds) {
		for _, c := range s.Rounds[a.RoundIdx].Categories {
			for _, q := range c.Clues {
				top = max(top, q.Value)
			}
		}
	}
	return max(Scores(s)[teamID], top)
}

// SetDailyDoubleTeam picks which team plays the Daily Double.
func (g *Game) SetDailyDoubleTeam(by, teamID string) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil || a.Stage != StageDailyDouble {
			return nil, userErr("No Daily Double is waiting for a wager.")
		}
		if findTeam(s, teamID) == nil {
			return nil, userErr("No such team.")
		}
		if a.DD.TeamID != teamID {
			a.DD.TeamID = teamID
			a.DD.WagerSet = false
			a.DD.Wager = 0
		}
		return nil, nil
	})
}

// SetDailyDoubleWager records the wager. playerID is set when a contestant on
// the playing team sends it, and empty when a presenter does.
func (g *Game) SetDailyDoubleWager(by, playerID string, wager int) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil || a.Stage != StageDailyDouble {
			return nil, userErr("Wagers are closed.")
		}
		if a.DD.TeamID == "" {
			return nil, userErr("The presenters haven't picked the team yet.")
		}
		if playerID != "" {
			p := findPlayer(s, playerID)
			if p == nil || p.TeamID != a.DD.TeamID {
				return nil, userErr("It's not your team's Daily Double.")
			}
			by = p.Name
		}
		limit := MaxDailyDoubleWager(s, a.DD.TeamID)
		if wager < 0 || wager > limit {
			return nil, userErr("Wager between 0 and %d.", limit)
		}
		a.DD.Wager = wager
		a.DD.WagerSet = true
		g.logf(s, by, "wagered %d on the Daily Double for %s", wager, teamName(s, a.DD.TeamID))
		return nil, nil
	})
}

// ShowDailyDouble puts the Daily Double's clue up for its team to answer.
func (g *Game) ShowDailyDouble(by string) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil || a.Stage != StageDailyDouble {
			return nil, userErr("No Daily Double is waiting.")
		}
		if a.DD.TeamID == "" || !a.DD.WagerSet {
			return nil, userErr("Pick the team and its wager first.")
		}
		a.Stage = StagePlay
		a.Answering = a.DD.TeamID
		return nil, nil
	})
}

// --- buzzers -------------------------------------------------------------------

func (g *Game) stopTimers() {
	for _, t := range []*Timer{&g.settleTimer, &g.windowTimer} {
		if *t != nil {
			(*t).Stop()
			*t = nil
		}
	}
}

func (g *Game) openBuzzers(s *State, a *ActiveClue) {
	a.OpenSeq++
	a.BuzzersOpen = true
	a.TimedOut = false
	a.Settling = false
	a.OpenedAt = g.clock.Now()
	a.Deadline = time.Time{}
	g.stopTimers()
	if w := s.Settings.BuzzWindowMs; w > 0 {
		d := time.Duration(w) * time.Millisecond
		a.Deadline = a.OpenedAt.Add(d)
		clueID, seq := a.ClueID, a.OpenSeq
		g.windowTimer = g.clock.AfterFunc(d, func() { g.windowExpired(clueID, seq) })
	}
}

// OpenBuzzers lets teams buzz in. clueID guards against a stale click.
func (g *Game) OpenBuzzers(by, clueID string) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil || a.ClueID != clueID {
			return nil, userErr("That clue isn't up any more.")
		}
		if a.Stage != StagePlay {
			return nil, userErr("The buzzers can't open now.")
		}
		if a.BuzzersOpen {
			return nil, nil
		}
		if a.DD != nil {
			return nil, userErr("Only the Daily Double's team answers.")
		}
		g.openBuzzers(s, a)
		return nil, nil
	})
}

// CloseBuzzers stops accepting buzzes. A team already answering keeps answering.
func (g *Game) CloseBuzzers(by string) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil || !a.BuzzersOpen {
			return nil, nil
		}
		a.BuzzersOpen = false
		a.Deadline = time.Time{}
		if g.windowTimer != nil {
			g.windowTimer.Stop()
			g.windowTimer = nil
		}
		return g.resolveNow(a), nil
	})
}

// ClearBuzzes forgets the queue and who is answering, for when the buzzes went
// wrong (a phone buzzed by itself, the Wi-Fi hiccupped). Judged teams stay out.
func (g *Game) ClearBuzzes(by string) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil || a.Stage != StagePlay {
			return nil, userErr("No clue is up.")
		}
		if a.DD != nil {
			return nil, userErr("The Daily Double's team can't be cleared; cancel the clue instead.")
		}
		g.stopTimers()
		a.Queue = nil
		a.Answering = ""
		a.Settling = false
		a.BuzzersOpen = false
		a.Deadline = time.Time{}
		a.Penalties = map[string]time.Time{}
		g.logf(s, by, "cleared the buzzes")
		return nil, nil
	})
}

func (g *Game) windowExpired(clueID string, seq int) {
	_ = g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil || a.ClueID != clueID || a.OpenSeq != seq || !a.BuzzersOpen || a.Answering != "" || a.Settling || len(a.Queue) > 0 {
			return nil, errNoop
		}
		a.BuzzersOpen = false
		a.TimedOut = true
		a.Deadline = time.Time{}
		return []Event{{Type: "sound", Sound: "timesUp", Role: "tv"}}, nil
	})
}

// errNoop makes change skip a timer whose moment passed.
var errNoop = UserError("")

// buzzRank is when a buzz counts as having happened, in milliseconds after
// the buzzers opened on the server.
//
// elapsed includes the time the "open" message took to reach the phone and
// the buzz took to come back. With compensation the phone's own reaction time
// is used instead, but it is never credited with more latency than the
// connection's measured round trip plus some slack, so a phone that lies or
// stalls gains little.
func buzzRank(st Settings, elapsed, reaction, rtt float64) float64 {
	if !st.Compensate || reaction < 0 {
		return elapsed
	}
	reaction = math.Min(reaction, elapsed)
	maxCredit := math.Min(math.Max(rtt, 0), 1000) + float64(st.CompensationSlackMs)
	return math.Max(reaction, elapsed-maxCredit)
}

// Buzz is a player pressing the buzzer. openSeq is the last opening the phone
// saw; reactionMs is the phone's time from seeing it to the tap (negative if
// unknown); rttMs is the connection's recent worst round trip.
func (g *Game) Buzz(playerID string, openSeq int, reactionMs, rttMs float64) string {
	result := BuzzClosed
	in := buzzIn{player: playerID, openSeq: openSeq, reaction: reactionMs, rtt: rttMs}
	_ = g.change(func(s *State) ([]Event, error) {
		var evs []Event
		var err error
		result, evs, err = g.buzz(s, in)
		return evs, err
	})
	return result
}

// buzzIn is one press of a buzzer, as Buzz received it.
type buzzIn struct {
	player        string
	openSeq       int
	reaction, rtt float64
}

func (g *Game) buzz(s *State, in buzzIn) (string, []Event, error) {
	a := s.Active
	p := findPlayer(s, in.player)
	if a == nil || a.Stage != StagePlay || p == nil {
		return BuzzClosed, nil, errNoop
	}
	team := p.TeamID
	if res := refusedBuzz(a, team); res != "" {
		return res, nil, errNoop
	}
	switch {
	case contains(a.Queue, team):
		return BuzzDuplicate, nil, g.teammateBuzz(s, team, in)
	case !a.BuzzersOpen || in.openSeq != a.OpenSeq:
		return g.earlyBuzz(s, team, in)
	}
	now := g.clock.Now()
	if now.Before(a.Penalties[in.player]) {
		return BuzzPenalty, nil, errNoop
	}
	return BuzzAccepted, g.acceptBuzz(s, newBuzz(s, team, in, now)), nil
}

// refusedBuzz is why a team may not buzz at all, or empty if it may.
func refusedBuzz(a *ActiveClue, team string) string {
	switch {
	case team == "":
		return BuzzNoTeam
	case contains(a.LockedOut, team):
		return BuzzLockedOut
	case a.Answering == team:
		return BuzzDuplicate
	}
	return ""
}

func newBuzz(s *State, team string, in buzzIn, now time.Time) Buzz {
	a := s.Active
	elapsed := float64(now.Sub(a.OpenedAt)) / float64(time.Millisecond)
	return Buzz{
		PlayerID: in.player, TeamID: team, OpenSeq: a.OpenSeq, At: now,
		ElapsedMs: elapsed, ReactionMs: in.reaction, RankMs: buzzRank(s.Settings, elapsed, in.reaction, in.rtt),
	}
}

func recordBuzz(a *ActiveClue, b Buzz) {
	if len(a.Buzzes) < maxBuzzLog {
		a.Buzzes = append(a.Buzzes, b)
	}
}

// teammateBuzz handles a buzz from a team already in the queue. If this
// player was quicker than the teammate but their buzz arrived later, the team
// moves up to where it deserves.
func (g *Game) teammateBuzz(s *State, team string, in buzzIn) error {
	a := s.Active
	now := g.clock.Now()
	seq, best := teamRank(a, team)
	if !a.BuzzersOpen || in.openSeq != a.OpenSeq || seq != a.OpenSeq || now.Before(a.Penalties[in.player]) {
		return errNoop
	}
	b := newBuzz(s, team, in, now)
	if b.RankMs >= best || len(a.Buzzes) >= maxBuzzLog {
		return errNoop
	}
	a.Buzzes = append(a.Buzzes, b)
	a.Queue = remove(a.Queue, team)
	g.enqueue(a, b)
	return nil
}

// earlyBuzz handles a buzz with the buzzers closed, or aimed at an earlier
// opening: anticipating the buzzers, as the show penalises.
func (g *Game) earlyBuzz(s *State, team string, in buzzIn) (string, []Event, error) {
	a := s.Active
	if a.Answering != "" || a.DD != nil {
		// Someone is answering with the buzzers closed: just ignored.
		return BuzzClosed, nil, errNoop
	}
	now := g.clock.Now()
	if d := s.Settings.EarlyPenaltyMs; d > 0 {
		a.Penalties[in.player] = now.Add(time.Duration(d) * time.Millisecond)
	}
	recordBuzz(a, Buzz{PlayerID: in.player, TeamID: team, OpenSeq: in.openSeq, At: now, ReactionMs: in.reaction, Rejected: BuzzEarly})
	return BuzzEarly, []Event{{Type: "toast", PlayerID: in.player, Role: "contestant", Kind: "early", Text: "Too early! Wait for the buzzers to light."}}, nil
}

// acceptBuzz queues a buzz made while the buzzers were open. The first one
// starts the settle window, or names the answering team at once without one.
func (g *Game) acceptBuzz(s *State, b Buzz) []Event {
	a := s.Active
	recordBuzz(a, b)
	g.enqueue(a, b)
	a.Deadline = time.Time{}
	if g.windowTimer != nil {
		g.windowTimer.Stop()
		g.windowTimer = nil
	}
	if a.Answering != "" || a.Settling {
		return nil
	}
	if s.Settings.SettleMs <= 0 {
		return g.resolveNow(a)
	}
	a.Settling = true
	clueID, seq := a.ClueID, a.OpenSeq
	g.settleTimer = g.clock.AfterFunc(time.Duration(s.Settings.SettleMs)*time.Millisecond, func() { g.settle(clueID, seq) })
	return nil
}

// enqueue inserts the team in rank order among the teams that buzzed during
// the same opening. Teams from earlier openings stay ahead.
func (g *Game) enqueue(a *ActiveClue, b Buzz) {
	pos := len(a.Queue)
	for i, t := range a.Queue {
		seq, rank := teamRank(a, t)
		if seq == b.OpenSeq && rank > b.RankMs {
			pos = i
			break
		}
	}
	a.Queue = append(a.Queue, "")
	copy(a.Queue[pos+1:], a.Queue[pos:])
	a.Queue[pos] = b.TeamID
}

// teamRank is the opening a queued team buzzed in and its best rank in it.
func teamRank(a *ActiveClue, team string) (int, float64) {
	seq, best := 0, math.Inf(1)
	for _, x := range a.Buzzes {
		if x.TeamID != team || x.Rejected != "" {
			continue
		}
		if x.OpenSeq > seq {
			seq, best = x.OpenSeq, x.RankMs
		} else if x.OpenSeq == seq {
			best = math.Min(best, x.RankMs)
		}
	}
	return seq, best
}

func (g *Game) settle(clueID string, seq int) {
	_ = g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil || a.ClueID != clueID || a.OpenSeq != seq || !a.Settling {
			return nil, errNoop
		}
		return g.resolveNow(a), nil
	})
}

// resolveNow names the answering team from the queue, if nobody is answering.
func (g *Game) resolveNow(a *ActiveClue) []Event {
	a.Settling = false
	if g.settleTimer != nil {
		g.settleTimer.Stop()
		g.settleTimer = nil
	}
	if a.Answering != "" || len(a.Queue) == 0 {
		return nil
	}
	a.Answering, a.Queue = a.Queue[0], a.Queue[1:]
	return []Event{{Type: "sound", Sound: "buzz", Role: "tv"}}
}

// --- judging -------------------------------------------------------------------

// eligibleTeams counts teams with players that may still answer.
func eligibleTeams(s *State, a *ActiveClue) int {
	n := 0
	for _, t := range s.Teams {
		if !contains(a.LockedOut, t.ID) && len(teamMembers(s, t.ID)) > 0 {
			n++
		}
	}
	return n
}

// Judge rules on the answering team. teamID must be the team the presenter
// saw answering, so a second presenter's late click is refused.
func (g *Game) Judge(by, clueID, teamID, outcome string) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil || a.ClueID != clueID {
			return nil, userErr("That clue isn't up any more.")
		}
		if a.Stage != StagePlay || a.Answering == "" || a.Answering != teamID {
			return nil, userErr("%s isn't answering any more.", teamName(s, teamID))
		}
		jc := &judging{
			g: g, s: s, a: a, clue: activeClue(s),
			cat: s.Rounds[a.RoundIdx].Categories[a.CatIdx].Name,
			j:   Judgment{TeamID: teamID, Outcome: outcome, Example: a.Example, PrevControl: s.ControlTeam, By: by},
		}
		jc.value = jc.clue.Value
		if a.DD != nil {
			jc.value = a.DD.Wager
		}
		var evs []Event
		switch outcome {
		case OutcomeCorrect:
			evs = jc.correct()
		case OutcomeIncorrect, OutcomePass:
			evs = jc.wrong(outcome)
		default:
			return nil, userErr("Unknown judgment.")
		}
		a.Judgments = append(a.Judgments, jc.j)
		g.logf(s, by, "judged %s %s on %s %d", teamName(s, teamID), outcome, jc.cat, jc.clue.Value)
		return evs, nil
	})
}

// judging is one Judge call in progress.
type judging struct {
	g     *Game
	s     *State
	a     *ActiveClue
	clue  *Clue
	cat   string
	value int
	j     Judgment
}

func (jc *judging) entry(delta int) {
	e := ScoreEntry{ID: NewID(), TeamID: jc.j.TeamID, Delta: delta, Reason: jc.cat, ClueID: jc.a.ClueID, At: jc.g.clock.Now(), By: jc.j.By}
	jc.s.Ledger = append(jc.s.Ledger, e)
	jc.j.EntryID = e.ID
}

// done ends the clue: nobody else answers it.
func (jc *judging) done() {
	a := jc.a
	a.Stage = StageDone
	a.BuzzersOpen = false
	a.Settling = false
	a.Deadline = time.Time{}
	jc.g.stopTimers()
}

func (jc *judging) correct() []Event {
	jc.entry(jc.value)
	jc.s.ControlTeam = jc.j.TeamID
	jc.done()
	return []Event{{Type: "sound", Sound: "correct", Role: "tv"}}
}

// wrong handles an incorrect answer, or a pass that costs nothing.
func (jc *judging) wrong(outcome string) []Event {
	a := jc.a
	var evs []Event
	if outcome == OutcomeIncorrect {
		if (jc.s.Settings.DeductWrong || a.DD != nil) && jc.value != 0 {
			jc.entry(-jc.value)
		}
		evs = append(evs, Event{Type: "sound", Sound: "wrong", Role: "tv"})
	}
	a.LockedOut = append(a.LockedOut, jc.j.TeamID)
	a.Answering = ""
	series := len(jc.clue.Examples) > 0
	if a.DD != nil || (series && a.Example+1 >= len(jc.clue.Examples)) {
		jc.done()
		return evs
	}
	if series {
		a.Example++
		jc.j.Advanced = true
	}
	return append(evs, jc.next()...)
}

// next hands the clue on after a wrong answer: to the next team in line,
// else to whoever buzzes next.
func (jc *judging) next() []Event {
	a := jc.a
	switch {
	case len(a.Queue) > 0:
		a.Answering, a.Queue = a.Queue[0], a.Queue[1:]
		return []Event{{Type: "sound", Sound: "buzz", Role: "tv"}}
	case eligibleTeams(jc.s, a) == 0:
		jc.done()
	case jc.j.Advanced:
		// The next example goes up with the buzzers closed.
		a.BuzzersOpen = false
		a.Deadline = time.Time{}
	case a.BuzzersOpen || a.Settling:
		// Still open: whoever buzzes next answers.
	default:
		jc.g.openBuzzers(jc.s, a)
		jc.j.Reopened = true
	}
	return nil
}

// Undo reverses the last judgment on the active clue: the score entry goes
// and the team is answering again.
func (g *Game) Undo(by, clueID string) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil || a.ClueID != clueID {
			return nil, userErr("That clue isn't up any more.")
		}
		if len(a.Judgments) == 0 {
			return nil, userErr("Nothing to undo.")
		}
		j := a.Judgments[len(a.Judgments)-1]
		a.Judgments = a.Judgments[:len(a.Judgments)-1]
		removeEntry(s, j.EntryID)
		s.ControlTeam = j.PrevControl
		if j.Reopened {
			g.closeReopened(a)
		}
		if j.Advanced && a.Example > 0 {
			a.Example--
		}
		answerAgain(a, j.TeamID)
		g.logf(s, by, "undid %s's %s judgment", teamName(s, j.TeamID), j.Outcome)
		return nil, nil
	})
}

func removeEntry(s *State, id string) {
	if id == "" {
		return
	}
	for i, e := range s.Ledger {
		if e.ID == id {
			s.Ledger = append(s.Ledger[:i:i], s.Ledger[i+1:]...)
			return
		}
	}
}

// closeReopened closes buzzers that a judgment reopened.
func (g *Game) closeReopened(a *ActiveClue) {
	a.BuzzersOpen = false
	a.Deadline = time.Time{}
	if g.windowTimer != nil {
		g.windowTimer.Stop()
		g.windowTimer = nil
	}
}

// answerAgain makes team the answering team again, ahead of whoever took
// over from it.
func answerAgain(a *ActiveClue, team string) {
	a.LockedOut = remove(a.LockedOut, team)
	if a.Answering != "" && a.Answering != team {
		a.Queue = append([]string{a.Answering}, remove(a.Queue, a.Answering)...)
	}
	a.Queue = remove(a.Queue, team)
	a.Answering = team
	if a.Stage == StageDone {
		a.Stage = StagePlay
	}
}

// SetExample shows another example of a series clue.
func (g *Game) SetExample(by string, idx int) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		clue := activeClue(s)
		if a == nil || clue == nil {
			return nil, userErr("No clue is up.")
		}
		if idx < 0 || idx >= len(clue.Examples) {
			return nil, userErr("No such example.")
		}
		a.Example = idx
		return nil, nil
	})
}

// RevealAnswer shows or hides the correct response on the TV and phones.
func (g *Game) RevealAnswer(by string, revealed bool) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil {
			return nil, userErr("No clue is up.")
		}
		if a.Revealed != revealed {
			a.Revealed = revealed
			if revealed {
				g.logf(s, by, "revealed the answer")
			}
		}
		return nil, nil
	})
}

// FinishClue blanks the square and goes back to the board.
func (g *Game) FinishClue(by string) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil {
			return nil, nil
		}
		g.stopTimers()
		if c := activeClue(s); c != nil {
			c.Played = true
		}
		s.Active = nil
		s.Screen = ScreenBoard
		return nil, nil
	})
}

// CancelClue goes back to the board as if the clue had never been picked:
// its score entries are removed and the square stays.
func (g *Game) CancelClue(by string) error {
	return g.change(func(s *State) ([]Event, error) {
		a := s.Active
		if a == nil {
			return nil, nil
		}
		g.stopTimers()
		ids := map[string]bool{}
		for _, j := range a.Judgments {
			if j.EntryID != "" {
				ids[j.EntryID] = true
			}
		}
		var ledger []ScoreEntry
		for _, e := range s.Ledger {
			if !ids[e.ID] {
				ledger = append(ledger, e)
			}
		}
		s.Ledger = ledger
		if len(a.Judgments) > 0 {
			s.ControlTeam = a.Judgments[0].PrevControl
		}
		s.Active = nil
		s.Screen = ScreenBoard
		g.logf(s, by, "cancelled the clue")
		return nil, nil
	})
}
