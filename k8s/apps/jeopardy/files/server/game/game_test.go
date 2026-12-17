package game

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type noPresence struct{}

func (noPresence) PlayerOnline(string) int { return 1 }
func (noPresence) TVs() int                { return 1 }
func (noPresence) Presenters() []string    { return nil }

type fixture struct {
	t      *testing.T
	g      *Game
	clock  *FakeClock
	events []Event
	teams  []string
	// players[i] is on teams[i%len(teams)].
	players []string
}

// newFixture starts a game with the demo board, the given number of teams and
// two players per team.
func newFixture(t *testing.T, teams int) *fixture {
	t.Helper()
	f := &fixture{t: t, clock: NewFakeClock()}
	f.g = New(nil, f.clock, func(evs []Event) { f.events = append(f.events, evs...) })
	for i := range teams {
		for j := range 2 {
			id, _ := f.join(name("P", i*2+j))
			if j == 0 {
				must(t, f.g.CreateTeam(id, name("Team ", i)))
				f.teams = append(f.teams, f.player(id).TeamID)
			} else {
				must(t, f.g.JoinTeam(id, f.teams[i]))
			}
			f.players = append(f.players, id)
		}
	}
	return f
}

func name(prefix string, i int) string { return prefix + string("ABCDEFGHIJKLMNOPQRSTUVWXYZ"[i]) }

// refused fails the test if err is nil: the action should have been refused.
func refused(t *testing.T, err error, what string) {
	t.Helper()
	if err == nil {
		t.Fatal(what)
	}
}

// check fails the test with the message unless ok.
func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func (f *fixture) join(n string) (string, string) {
	f.t.Helper()
	id, tok, err := f.g.Join(n)
	must(f.t, err)
	return id, tok
}

func (f *fixture) player(id string) Player {
	var p Player
	f.g.Read(func(s *State) { p = *findPlayer(s, id) })
	return p
}

func (f *fixture) active() ActiveClue {
	var a ActiveClue
	f.g.Read(func(s *State) {
		if s.Active == nil {
			f.t.Fatal("no active clue")
		}
		a = *s.Active
		a.Queue = append([]string(nil), a.Queue...)
		a.LockedOut = append([]string(nil), a.LockedOut...)
	})
	return a
}

func (f *fixture) scores() map[string]int {
	var m map[string]int
	f.g.Read(func(s *State) { m = Scores(s) })
	return m
}

// clue returns the ID of a demo clue by category index and row.
func (f *fixture) clue(cat, row int) string {
	var id string
	f.g.Read(func(s *State) { id = s.Rounds[0].Categories[cat].Clues[row].ID })
	return id
}

// teamPlayer is the first player of team i.
func (f *fixture) teamPlayer(i int) string { return f.players[i*2] }

func (f *fixture) open(clueID string) int {
	f.t.Helper()
	must(f.t, f.g.OpenBuzzers("host", clueID))
	return f.active().OpenSeq
}

func (f *fixture) sounds() []string {
	var out []string
	for _, e := range f.events {
		if e.Type == "sound" {
			out = append(out, e.Sound)
		}
	}
	return out
}

// Science 100: a plain clue.
const plainCat = 1

func TestJoinNameCollisionIsCaseInsensitive(t *testing.T) {
	f := newFixture(t, 0)
	f.join("  Tom   Jones ")
	_, _, err := f.g.Join("tom jones")
	var taken *NameTakenError
	if !errors.As(err, &taken) || taken.Name != "Tom Jones" {
		t.Fatalf("want NameTakenError for Tom Jones, got %v", err)
	}
}

func TestClaimRevokesOldDevice(t *testing.T) {
	f := newFixture(t, 0)
	id, oldTok := f.join("Ana")
	f.events = nil
	cid, newTok, err := f.g.Claim("ANA")
	must(t, err)
	if cid != id {
		t.Fatalf("claim gave player %s, want %s", cid, id)
	}
	if _, ok := f.g.PlayerForToken(oldTok); ok {
		t.Error("old token still works after a claim")
	}
	if got, ok := f.g.PlayerForToken(newTok); !ok || got != id {
		t.Error("new token doesn't identify the player")
	}
	if len(f.events) == 0 || f.events[0].Type != EventRevalidate {
		t.Errorf("claim must revalidate connections, events %v", f.events)
	}
}

func TestTeamLimitAndLock(t *testing.T) {
	f := newFixture(t, 0)
	st := DefaultSettings()
	st.MaxTeams = 1
	must(t, f.g.SetSettings("host", st))
	a, _ := f.join("A")
	b, _ := f.join("B")
	must(t, f.g.CreateTeam(a, "One"))
	if err := f.g.CreateTeam(b, "Two"); err == nil {
		t.Fatal("created a team past the limit")
	}
	if err := f.g.CreateTeam(b, "one"); err == nil {
		t.Fatal("created a team with a duplicate name")
	}
	st.TeamChangesLocked = true
	st.MaxTeams = 5
	must(t, f.g.SetSettings("host", st))
	// A player with no team can still join one while teams are locked...
	must(t, f.g.JoinTeam(b, f.player(a).TeamID))
	// ...but cannot leave or create one.
	if err := f.g.LeaveTeam(b); err == nil {
		t.Error("left a team while teams are locked")
	}
	c, _ := f.join("C")
	if err := f.g.CreateTeam(c, "Three"); err == nil {
		t.Error("created a team while teams are locked")
	}
}

func TestNoTeamSwitchDuringClue(t *testing.T) {
	f := newFixture(t, 2)
	must(t, f.g.SelectClue("host", f.clue(plainCat, 0)))
	if err := f.g.JoinTeam(f.teamPlayer(0), f.teams[1]); err == nil {
		t.Fatal("switched teams during a clue")
	}
}

func TestEarlyBuzzIsPenalised(t *testing.T) {
	f := newFixture(t, 2)
	st := DefaultSettings()
	st.EarlyPenaltyMs = 250
	must(t, f.g.SetSettings("host", st))
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	p := f.teamPlayer(0)

	if got := f.g.Buzz(p, 0, -1, 0); got != BuzzEarly {
		t.Fatalf("buzz before open: got %s, want early", got)
	}
	f.clock.Advance(100 * time.Millisecond)
	seq := f.open(id)
	if got := f.g.Buzz(p, seq, 10, 20); got != BuzzPenalty {
		t.Fatalf("buzz during penalty: got %s, want penalty", got)
	}
	// The other team is not affected.
	if got := f.g.Buzz(f.teamPlayer(1), seq, 10, 20); got != BuzzAccepted {
		t.Fatalf("other team's buzz: got %s", got)
	}
	f.clock.Advance(200 * time.Millisecond)
	if got := f.g.Buzz(p, seq, 10, 20); got != BuzzAccepted {
		t.Fatalf("buzz after penalty: got %s", got)
	}
}

func TestBuzzWithStaleOpenSeqIsEarly(t *testing.T) {
	// The phone tapped before it had seen the buzzers open: it anticipated.
	f := newFixture(t, 2)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	if got := f.g.Buzz(f.teamPlayer(0), seq-1, 5, 20); got != BuzzEarly {
		t.Fatalf("got %s, want early", got)
	}
	if got := f.g.Buzz(f.teamPlayer(1), seq, 5, 20); got != BuzzAccepted {
		t.Fatalf("got %s, want accepted", got)
	}
}

func TestEachTeamQueuesOnce(t *testing.T) {
	f := newFixture(t, 3)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	f.g.Buzz(f.players[0], seq, 100, 20)
	if got := f.g.Buzz(f.players[1], seq, 50, 20); got != BuzzDuplicate {
		t.Fatalf("teammate's second buzz: got %s, want duplicate", got)
	}
	if got := f.g.Buzz(f.players[0], seq, 50, 20); got != BuzzDuplicate {
		t.Fatalf("same player's second buzz: got %s, want duplicate", got)
	}
	f.g.Buzz(f.players[2], seq, 100, 20)
	f.clock.Advance(time.Second)
	a := f.active()
	if a.Answering != f.teams[0] || len(a.Queue) != 1 || a.Queue[0] != f.teams[1] {
		t.Fatalf("answering %s queue %v", a.Answering, a.Queue)
	}
}

func TestSettleOrdersByCompensatedReaction(t *testing.T) {
	f := newFixture(t, 3)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	// Team 0's buzz arrives first but its player reacted slowest; team 2 is on
	// a laggy phone but reacted fastest.
	f.clock.Advance(80 * time.Millisecond)
	f.g.Buzz(f.teamPlayer(0), seq, 70, 20) // credit capped at rtt+slack
	f.clock.Advance(60 * time.Millisecond)
	f.g.Buzz(f.teamPlayer(1), seq, 90, 60)
	f.clock.Advance(60 * time.Millisecond)
	f.g.Buzz(f.teamPlayer(2), seq, 40, 200)
	a := f.active()
	if a.Answering != "" || !a.Settling {
		t.Fatalf("named a team before the settle window: %+v", a)
	}
	f.clock.Advance(300 * time.Millisecond)
	a = f.active()
	if a.Answering != f.teams[2] {
		t.Fatalf("answering %s, want team 2 (fastest reaction)", a.Answering)
	}
	if len(a.Queue) != 2 || a.Queue[0] != f.teams[0] || a.Queue[1] != f.teams[1] {
		t.Fatalf("queue %v, want team 0 then team 1", a.Queue)
	}
	if got := f.sounds(); len(got) == 0 || got[len(got)-1] != "buzz" {
		t.Errorf("no buzz sound: %v", got)
	}
}

func TestQuickerTeammateMovesTeamUp(t *testing.T) {
	f := newFixture(t, 2)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	f.clock.Advance(50 * time.Millisecond)
	f.g.Buzz(f.players[0], seq, 50, 10) // team 0, slow reaction, fast Wi-Fi
	f.g.Buzz(f.players[2], seq, 40, 10) // team 1
	f.clock.Advance(60 * time.Millisecond)
	if got := f.g.Buzz(f.players[1], seq, 30, 100); got != BuzzDuplicate { // team 0's quicker player
		t.Fatalf("teammate: %s", got)
	}
	f.clock.Advance(time.Second)
	if a := f.active(); a.Answering != f.teams[0] {
		t.Fatalf("answering %s, want team 0 thanks to its quicker player", a.Answering)
	}
}

func TestCompensationCannotBeAbused(t *testing.T) {
	st := DefaultSettings()
	// 300ms elapsed on a 20ms connection claiming a 1ms reaction is credited
	// with at most 20+60ms of latency.
	if got := buzzRank(st, 300, 1, 20); got != 220 {
		t.Fatalf("rank %v, want 220", got)
	}
	// A reaction longer than the elapsed time is impossible; elapsed wins.
	if got := buzzRank(st, 100, 500, 20); got != 100 {
		t.Fatalf("rank %v, want 100", got)
	}
	st.Compensate = false
	if got := buzzRank(st, 300, 1, 20); got != 300 {
		t.Fatalf("rank %v, want 300 without compensation", got)
	}
}

func TestWrongAnswerPassesToNextInQueue(t *testing.T) {
	f := newFixture(t, 3)
	id := f.clue(plainCat, 1) // 200
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	for i := range 3 {
		f.g.Buzz(f.teamPlayer(i), seq, float64(10*(i+1)), 20)
		f.clock.Advance(5 * time.Millisecond)
	}
	f.clock.Advance(time.Second)
	refused(t, f.g.Judge("host", id, f.teams[1], OutcomeIncorrect), "judged a team that isn't answering")
	must(t, f.g.Judge("host", id, f.teams[0], OutcomeIncorrect))
	a := f.active()
	check(t, a.Answering == f.teams[1], "answering %s, want team 1", a.Answering)
	// A second presenter's click on the same judgment is refused.
	refused(t, f.g.Judge("host2", id, f.teams[0], OutcomeIncorrect), "double judgment accepted")
	must(t, f.g.Judge("host", id, f.teams[1], OutcomeCorrect))
	sc := f.scores()
	if sc[f.teams[0]] != -200 || sc[f.teams[1]] != 200 || sc[f.teams[2]] != 0 {
		t.Fatalf("scores %v", sc)
	}
	a = f.active()
	if a.Stage != StageDone {
		t.Fatalf("stage %s, want done", a.Stage)
	}
	var control string
	f.g.Read(func(s *State) { control = s.ControlTeam })
	if control != f.teams[1] {
		t.Error("correct answer didn't take control of the board")
	}
	// Locked-out teams can't buzz back in.
	if got := f.g.Buzz(f.teamPlayer(0), a.OpenSeq, 1, 1); got == BuzzAccepted {
		t.Error("locked-out team buzzed")
	}
}

func TestWrongWithEmptyQueueReopensBuzzers(t *testing.T) {
	f := newFixture(t, 2)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	f.g.Buzz(f.teamPlayer(0), seq, 10, 10)
	f.clock.Advance(time.Second)
	must(t, f.g.CloseBuzzers("host"))
	must(t, f.g.Judge("host", id, f.teams[0], OutcomeIncorrect))
	a := f.active()
	if !a.BuzzersOpen || a.OpenSeq != seq+1 {
		t.Fatalf("buzzers not reopened: %+v", a)
	}
	// A phone still on the old opening is early.
	if got := f.g.Buzz(f.teamPlayer(1), seq, 10, 10); got != BuzzEarly {
		t.Fatalf("got %s, want early", got)
	}
}

func TestLastTeamWrongEndsClue(t *testing.T) {
	f := newFixture(t, 1)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	f.g.Buzz(f.teamPlayer(0), f.open(id), 10, 10)
	f.clock.Advance(time.Second)
	must(t, f.g.Judge("host", id, f.teams[0], OutcomeIncorrect))
	if a := f.active(); a.Stage != StageDone || a.BuzzersOpen {
		t.Fatalf("clue not done: %+v", a)
	}
}

func TestDeductWrongOff(t *testing.T) {
	f := newFixture(t, 2)
	st := DefaultSettings()
	st.DeductWrong = false
	must(t, f.g.SetSettings("host", st))
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	f.g.Buzz(f.teamPlayer(0), f.open(id), 10, 10)
	f.clock.Advance(time.Second)
	must(t, f.g.Judge("host", id, f.teams[0], OutcomeIncorrect))
	if sc := f.scores(); sc[f.teams[0]] != 0 {
		t.Fatalf("score %d, want 0", sc[f.teams[0]])
	}
}

func TestSeriesClueAdvancesExamplePerWrongAnswer(t *testing.T) {
	f := newFixture(t, 3)
	id := f.clue(0, 0) // Slop or Not? 100, 6 examples
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	f.g.Buzz(f.teamPlayer(0), seq, 10, 10)
	f.clock.Advance(10 * time.Millisecond)
	f.g.Buzz(f.teamPlayer(1), seq, 20, 10)
	f.clock.Advance(time.Second)
	must(t, f.g.Judge("host", id, f.teams[0], OutcomeIncorrect))
	a := f.active()
	check(t, a.Example == 1 && a.Answering == f.teams[1], "example %d answering %s, want example 1 for team 1", a.Example, a.Answering)
	must(t, f.g.Judge("host", id, f.teams[1], OutcomeIncorrect))
	a = f.active()
	// Nobody left in the queue: the third example goes up with buzzers closed.
	check(t, a.Example == 2 && !a.BuzzersOpen && a.Answering == "", "after second wrong: %+v", a)
	f.g.Buzz(f.teamPlayer(2), f.open(id), 10, 10)
	f.clock.Advance(time.Second)
	must(t, f.g.Judge("host", id, f.teams[2], OutcomeCorrect))
	if sc := f.scores(); sc[f.teams[2]] != 100 || sc[f.teams[0]] != -100 {
		t.Fatalf("scores %v", sc)
	}
	// Undo walks the example back too.
	must(t, f.g.Undo("host", id))
	must(t, f.g.Undo("host", id))
	a = f.active()
	if a.Example != 1 || a.Answering != f.teams[1] || a.Stage != StagePlay {
		t.Fatalf("after two undos: %+v", a)
	}
}

func TestSeriesClueEndsAfterLastExample(t *testing.T) {
	f := newFixture(t, 3)
	id := f.clue(0, 0)
	d := f.g.Board()
	d.Rounds[0].Categories[0].Clues[0].Examples = d.Rounds[0].Categories[0].Clues[0].Examples[:2]
	_, err := f.g.SetBoard("host", d)
	must(t, err)
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	for i := range 3 {
		f.g.Buzz(f.teamPlayer(i), seq, float64(i), 10)
	}
	f.clock.Advance(time.Second)
	a := f.active()
	must(t, f.g.Judge("host", id, a.Answering, OutcomeIncorrect))
	a = f.active()
	must(t, f.g.Judge("host", id, a.Answering, OutcomeIncorrect))
	if a = f.active(); a.Stage != StageDone {
		t.Fatalf("stage %s after the last example, want done", a.Stage)
	}
}

func TestUndoMistakenCorrect(t *testing.T) {
	// The incident: a wrong answer judged correct. Undo puts the team back
	// on the spot so it can be judged again, and the others still get a turn.
	f := newFixture(t, 2)
	id := f.clue(plainCat, 2)
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	f.g.Buzz(f.teamPlayer(0), seq, 10, 10)
	f.g.Buzz(f.teamPlayer(1), seq, 20, 10)
	f.clock.Advance(time.Second)
	must(t, f.g.Judge("host", id, f.teams[0], OutcomeCorrect))
	must(t, f.g.Undo("host", id))
	if sc := f.scores(); sc[f.teams[0]] != 0 {
		t.Fatalf("score %d after undo, want 0", sc[f.teams[0]])
	}
	must(t, f.g.Judge("host", id, f.teams[0], OutcomeIncorrect))
	must(t, f.g.Judge("host", id, f.teams[1], OutcomeCorrect))
	if sc := f.scores(); sc[f.teams[0]] != -300 || sc[f.teams[1]] != 300 {
		t.Fatalf("scores %v", sc)
	}
}

func TestUndoWrongWhileNextTeamAnswering(t *testing.T) {
	f := newFixture(t, 3)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	for i := range 3 {
		f.g.Buzz(f.teamPlayer(i), seq, float64(10*i), 10)
	}
	f.clock.Advance(time.Second)
	must(t, f.g.Judge("host", id, f.teams[0], OutcomeIncorrect))
	must(t, f.g.Undo("host", id))
	a := f.active()
	if a.Answering != f.teams[0] || len(a.Queue) != 2 || a.Queue[0] != f.teams[1] {
		t.Fatalf("answering %s queue %v", a.Answering, a.Queue)
	}
	if len(a.LockedOut) != 0 {
		t.Fatalf("locked out %v after undo", a.LockedOut)
	}
}

func TestCancelClueRemovesItsScores(t *testing.T) {
	f := newFixture(t, 2)
	id := f.clue(plainCat, 4)
	must(t, f.g.SelectClue("host", id))
	f.g.Buzz(f.teamPlayer(0), f.open(id), 10, 10)
	f.clock.Advance(time.Second)
	must(t, f.g.Judge("host", id, f.teams[0], OutcomeCorrect))
	must(t, f.g.CancelClue("host"))
	if sc := f.scores(); sc[f.teams[0]] != 0 {
		t.Fatalf("score %d after cancel", sc[f.teams[0]])
	}
	var played bool
	f.g.Read(func(s *State) { played = s.Rounds[0].Categories[plainCat].Clues[4].Played; _ = s })
	if played {
		t.Error("cancelled clue marked played")
	}
}

func TestFinishMarksPlayed(t *testing.T) {
	f := newFixture(t, 1)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	must(t, f.g.FinishClue("host"))
	f.g.Read(func(s *State) {
		if !s.Rounds[0].Categories[plainCat].Clues[0].Played || s.Active != nil {
			t.Error("finish didn't blank the square")
		}
	})
}

func TestBuzzWindowTimesOut(t *testing.T) {
	f := newFixture(t, 2)
	st := DefaultSettings()
	st.BuzzWindowMs = 5000
	must(t, f.g.SetSettings("host", st))
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	f.clock.Advance(5001 * time.Millisecond)
	a := f.active()
	if a.BuzzersOpen || !a.TimedOut {
		t.Fatalf("window didn't expire: %+v", a)
	}
	if got := f.sounds(); got[len(got)-1] != "timesUp" {
		t.Errorf("sounds %v", got)
	}
	if got := f.g.Buzz(f.teamPlayer(0), seq, 10, 10); got != BuzzEarly {
		t.Errorf("buzz after time's up: %s", got)
	}
}

func TestBuzzStopsWindow(t *testing.T) {
	f := newFixture(t, 2)
	st := DefaultSettings()
	st.BuzzWindowMs = 1000
	must(t, f.g.SetSettings("host", st))
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	f.g.Buzz(f.teamPlayer(0), f.open(id), 10, 10)
	f.clock.Advance(2 * time.Second)
	if a := f.active(); a.TimedOut || a.Answering != f.teams[0] {
		t.Fatalf("%+v", a)
	}
}

func dailyDouble(f *fixture) string {
	var id string
	f.g.Read(func(s *State) {
		for _, c := range s.Rounds[0].Categories {
			for _, q := range c.Clues {
				if q.DailyDouble {
					id = q.ID
				}
			}
		}
	})
	return id
}

func TestDailyDouble(t *testing.T) {
	f := newFixture(t, 2)
	must(t, f.g.AdjustScore("host", f.teams[1], 1500, "test"))
	id := dailyDouble(f)
	must(t, f.g.SelectClue("host", id))
	if got := f.sounds(); got[len(got)-1] != "dailyDouble" {
		t.Errorf("sounds %v", got)
	}
	// Nobody can buzz on a Daily Double.
	if got := f.g.Buzz(f.teamPlayer(0), 0, 1, 1); got == BuzzAccepted || got == BuzzEarly {
		t.Fatalf("buzz on a Daily Double: %s", got)
	}
	if err := f.g.ShowDailyDouble("host"); err == nil {
		t.Fatal("showed the clue without a wager")
	}
	must(t, f.g.SetDailyDoubleTeam("host", f.teams[1]))
	if err := f.g.SetDailyDoubleWager("", f.teamPlayer(0), 100); err == nil {
		t.Fatal("the other team wagered")
	}
	if err := f.g.SetDailyDoubleWager("", f.teamPlayer(1), 1501); err == nil {
		t.Fatal("wagered more than the score")
	}
	must(t, f.g.SetDailyDoubleWager("", f.teamPlayer(1), 1500))
	must(t, f.g.ShowDailyDouble("host"))
	if a := f.active(); a.Answering != f.teams[1] {
		t.Fatalf("answering %s", a.Answering)
	}
	must(t, f.g.Judge("host", id, f.teams[1], OutcomeIncorrect))
	if sc := f.scores(); sc[f.teams[1]] != 0 {
		t.Fatalf("score %d, want 0", sc[f.teams[1]])
	}
	if a := f.active(); a.Stage != StageDone {
		t.Fatal("a wrong Daily Double must end the clue")
	}
}

func TestDailyDoubleWagerFloorIsRoundTop(t *testing.T) {
	f := newFixture(t, 1)
	must(t, f.g.SelectClue("host", dailyDouble(f)))
	must(t, f.g.SetDailyDoubleTeam("host", f.teams[0]))
	must(t, f.g.SetDailyDoubleWager("host", "", 500))
	if err := f.g.SetDailyDoubleWager("host", "", 501); err == nil {
		t.Fatal("wager over the round's top value with no score")
	}
}

func TestFinalJeopardy(t *testing.T) {
	f := newFixture(t, 2)
	must(t, f.g.AdjustScore("host", f.teams[0], 1000, "test"))
	must(t, f.g.SetRound("host", 1))
	p0, p1 := f.teamPlayer(0), f.teamPlayer(1)
	refused(t, f.g.SetFinalWager("", p0, "", 100), "wagered before the category")
	must(t, f.g.SetFinalPhase("host", FinalCategory))
	refused(t, f.g.SetFinalWager("", p0, "", 1001), "wagered more than the score")
	must(t, f.g.SetFinalWager("", p0, "", 600))
	refused(t, f.g.SetFinalWager("", p1, "", 1), "a team with no score wagered more than 0")
	refused(t, f.g.AddStroke(p0, []int{1, 1, 2, 2}), "drew before the clue")
	must(t, f.g.SetFinalPhase("host", FinalClueUp))
	refused(t, f.g.SetFinalWager("", p0, "", 10), "changed the wager after the clue")
	must(t, f.g.AddStroke(p0, []int{0, 0, 1000, 1000}))
	must(t, f.g.AddStroke(f.players[1], []int{5, 5, 6, 6}))
	refused(t, f.g.AddStroke(p0, []int{0, 0, 1001, 0}), "accepted an out-of-range point")
	refused(t, f.g.AddStroke(p0, []int{0, 0, 1}), "accepted an odd number of coordinates")
	must(t, f.g.UndoStroke(p0)) // removes p0's own line, not the teammate's
	f.g.Read(func(s *State) {
		st := s.Final.Teams[f.teams[0]].Strokes
		check(t, len(st) == 1 && st[0].By == f.players[1], "strokes after undo %+v", st)
	})
	f.clock.Advance(31 * time.Second)
	f.g.Read(func(s *State) {
		check(t, s.Final.Phase == FinalLocked, "phase %s after the timer, want locked", s.Final.Phase)
	})
	refused(t, f.g.AddStroke(p0, []int{1, 1, 2, 2}), "drew after time ran out")
	// Going back is allowed; going forward again too.
	must(t, f.g.SetFinalPhase("host", FinalIntro))
	for _, ph := range []string{FinalCategory, FinalClueUp, FinalLocked, FinalReveal} {
		must(t, f.g.SetFinalPhase("host", ph))
	}
	must(t, f.g.ShowFinalTeam("host", f.teams[0]))
	must(t, f.g.JudgeFinal("host", f.teams[0], OutcomeCorrect))
	must(t, f.g.JudgeFinal("host", f.teams[0], OutcomeIncorrect)) // re-judge replaces
	check(t, f.scores()[f.teams[0]] == 400, "score %d, want 400", f.scores()[f.teams[0]])
	must(t, f.g.JudgeFinal("host", f.teams[0], ""))
	check(t, f.scores()[f.teams[0]] == 1000, "score %d after undo, want 1000", f.scores()[f.teams[0]])
}

func TestFinalSkipAheadRefused(t *testing.T) {
	f := newFixture(t, 1)
	must(t, f.g.SetRound("host", 1))
	if err := f.g.SetFinalPhase("host", FinalClueUp); err == nil {
		t.Fatal("skipped the category")
	}
}

func TestMergePlayersKeepsBothDevices(t *testing.T) {
	f := newFixture(t, 1)
	a, ta := f.join("Sam")
	b, tb := f.join("Samuel")
	must(t, f.g.MergePlayers("host", a, b))
	for _, tok := range []string{ta, tb} {
		if id, ok := f.g.PlayerForToken(tok); !ok || id != b {
			t.Fatalf("token maps to %q, want %q", id, b)
		}
	}
	if _, _, err := f.g.Join("Sam"); err != nil {
		t.Error("merged-away name is still taken")
	}
}

func TestMergeTeams(t *testing.T) {
	f := newFixture(t, 2)
	must(t, f.g.AdjustScore("host", f.teams[0], 300, "x"))
	must(t, f.g.AdjustScore("host", f.teams[1], 200, "x"))
	must(t, f.g.MergeTeams("host", f.teams[0], f.teams[1], true))
	if sc := f.scores(); sc[f.teams[1]] != 500 || len(sc) != 1 {
		t.Fatalf("scores %v", sc)
	}
	if p := f.player(f.players[0]); p.TeamID != f.teams[1] {
		t.Fatal("player not moved")
	}
}

func TestMergeTeamsDuringClue(t *testing.T) {
	f := newFixture(t, 3)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	seq := f.open(id)
	for i := range 3 {
		f.g.Buzz(f.teamPlayer(i), seq, float64(i), 10)
	}
	f.clock.Advance(time.Second)
	// Team 0 answering, 1 and 2 queued. Merge 0 into 2.
	must(t, f.g.MergeTeams("host", f.teams[0], f.teams[2], false))
	a := f.active()
	if a.Answering != f.teams[2] || len(a.Queue) != 1 || a.Queue[0] != f.teams[1] {
		t.Fatalf("answering %s queue %v", a.Answering, a.Queue)
	}
}

func TestDeleteTeamDuringClue(t *testing.T) {
	f := newFixture(t, 2)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	f.g.Buzz(f.teamPlayer(0), f.open(id), 1, 1)
	f.clock.Advance(time.Second)
	must(t, f.g.DeleteTeam("host", f.teams[0]))
	if a := f.active(); a.Answering != "" {
		t.Fatalf("deleted team still answering")
	}
}

func TestRestoreClosesBuzzers(t *testing.T) {
	f := newFixture(t, 2)
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	f.g.Buzz(f.teamPlayer(0), f.open(id), 1, 1)
	b, _, err := f.g.TakeSnapshot(true)
	must(t, err)
	var s State
	must(t, json.Unmarshal(b, &s))
	g2 := New(&s, NewFakeClock(), nil)
	g2.Read(func(s *State) {
		a := s.Active
		if a.BuzzersOpen || a.Settling || a.Answering != f.teams[0] {
			t.Fatalf("restored clue %+v", a)
		}
	})
}

func TestViewsDoNotLeak(t *testing.T) {
	f := newFixture(t, 2)
	// Daily Double: neither the TV nor contestants learn it before it's picked.
	var ddAnswer, answer string
	dd := dailyDouble(f)
	f.g.Read(func(s *State) {
		ddAnswer = activeClueAnswer(s, dd)
		answer = s.Rounds[0].Categories[plainCat].Clues[0].Answer
	})
	check := func(stage string, forbidden ...string) {
		t.Helper()
		for _, role := range []string{RoleTV, RoleContestant} {
			b, _, err := f.g.ViewJSON(role, f.players[0], "", noPresence{})
			must(t, err)
			for _, x := range forbidden {
				if strings.Contains(string(b), x) {
					t.Errorf("%s: %s view contains %q", stage, role, x)
				}
			}
			if strings.Contains(string(b), "tokenHash") || strings.Contains(string(b), "dailyDouble\":true") {
				t.Errorf("%s: %s view leaks tokens or the Daily Double", stage, role)
			}
		}
	}
	check("board", ddAnswer, answer, "Category")
	id := f.clue(plainCat, 0)
	must(t, f.g.SelectClue("host", id))
	check("clue up", answer)
	must(t, f.g.RevealAnswer("host", true))
	b, _, _ := f.g.ViewJSON(RoleTV, "", "", noPresence{})
	if !strings.Contains(string(b), answer) {
		t.Error("revealed answer missing from the TV")
	}
	// The presenter always has it, but never device tokens.
	must(t, f.g.RevealAnswer("host", false))
	b, _, _ = f.g.ViewJSON(RolePresenter, "", "host", noPresence{})
	if !strings.Contains(string(b), answer) || strings.Contains(string(b), "tokenHashes") {
		t.Error("presenter view wrong")
	}
}

func activeClueAnswer(s *State, id string) string {
	ri, ci, qi, _ := locateClue(s, id)
	return s.Rounds[ri].Categories[ci].Clues[qi].Answer
}

func TestHiddenCategoryNames(t *testing.T) {
	f := newFixture(t, 1)
	b, _, _ := f.g.ViewJSON(RoleTV, "", "", noPresence{})
	if strings.Contains(string(b), "World Capitals") {
		t.Fatal("hidden category name sent to the TV")
	}
	must(t, f.g.RevealCategory("host", 0, 2, true))
	b, _, _ = f.g.ViewJSON(RoleTV, "", "", noPresence{})
	if !strings.Contains(string(b), "World Capitals") {
		t.Fatal("revealed category name missing")
	}
}

func TestSetBoardKeepsProgress(t *testing.T) {
	f := newFixture(t, 1)
	id := f.clue(plainCat, 0)
	must(t, f.g.SetPlayed("host", id, true))
	must(t, f.g.RevealCategory("host", 0, plainCat, true))
	doc := f.g.Board()
	doc.Rounds[0].Categories[plainCat].Name = "Sciences"
	doc.Rounds[0].Categories[plainCat].Clues[0].MediaID = "missing"
	dropped, err := f.g.SetBoard("host", doc)
	must(t, err)
	if dropped != 1 {
		t.Errorf("dropped %d media refs, want 1", dropped)
	}
	f.g.Read(func(s *State) {
		c := s.Rounds[0].Categories[plainCat]
		if c.Name != "Sciences" || !c.Revealed || !c.Clues[0].Played {
			t.Fatalf("progress lost: %+v", c)
		}
	})
}

func TestNewGameKeepsPlayers(t *testing.T) {
	f := newFixture(t, 2)
	must(t, f.g.AdjustScore("host", f.teams[0], 100, "x"))
	must(t, f.g.NewGame("host", true))
	if sc := f.scores(); sc[f.teams[0]] != 0 || len(sc) != 2 {
		t.Fatalf("scores %v", sc)
	}
	must(t, f.g.NewGame("host", false))
	f.g.Read(func(s *State) {
		if len(s.Players) != 0 || len(s.Teams) != 0 {
			t.Fatal("players kept")
		}
	})
}

func TestCleanName(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"  a  b ", "a b"},
		{"x\u0000y", "xy"},
		{strings.Repeat("z", 40), strings.Repeat("z", 24)},
		{"tab\tname\nline", "tab name line"},
	} {
		if got := CleanName(c.in); got != c.want {
			t.Errorf("CleanName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
