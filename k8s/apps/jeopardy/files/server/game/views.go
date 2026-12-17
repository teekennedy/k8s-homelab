package game

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"
)

// What each kind of screen is sent. Contestants and the TV only ever get what
// is on the TV: no correct response before it is revealed, no Daily Double
// before it is picked, no clue before it is up.

// Presence says who is connected.
type Presence interface {
	PlayerOnline(playerID string) int
	TVs() int
	Presenters() []string
}

// Roles.
const (
	RoleContestant = "contestant"
	RoleTV         = "tv"
	RolePresenter  = "presenter"
)

// MediaRef is a file the page can load.
type MediaRef struct {
	URL  string `json:"url"`
	Kind string `json:"kind"`
}

func mediaRef(s *State, id string) *MediaRef {
	if id == "" {
		return nil
	}
	m, ok := s.Media[id]
	if !ok {
		return nil
	}
	return &MediaRef{URL: "/media/" + m.ID, Kind: m.Kind}
}

// MemberView is a player as everyone sees them.
type MemberView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

// TeamView is a team as everyone sees it.
type TeamView struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Score   int          `json:"score"`
	Control bool         `json:"control"`
	Members []MemberView `json:"members"`
}

// SquareView is one square of the board.
type SquareView struct {
	ID     string `json:"id"`
	Value  int    `json:"value"`
	Played bool   `json:"played"`
	Active bool   `json:"active"`
}

// CategoryView is a column; Name is empty until revealed.
type CategoryView struct {
	Name     string       `json:"name"`
	Revealed bool         `json:"revealed"`
	Squares  []SquareView `json:"squares"`
}

// BoardView is the current round's board.
type BoardView struct {
	RoundIdx   int            `json:"roundIdx"`
	RoundName  string         `json:"roundName"`
	Kind       string         `json:"kind"`
	Categories []CategoryView `json:"categories"`
}

// TeamRef names a team.
type TeamRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ExampleView is the example on screen.
type ExampleView struct {
	Index int       `json:"index"`
	Count int       `json:"count"`
	Text  string    `json:"text"`
	Media *MediaRef `json:"media,omitempty"`
}

// JudgmentView is a past judgment on the clue.
type JudgmentView struct {
	Team    TeamRef `json:"team"`
	Outcome string  `json:"outcome"`
	Example int     `json:"example"`
}

// ClueView is the clue on screen.
type ClueView struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	Value    int    `json:"value"`
	Stage    string `json:"stage"`
	// dailyDouble, reading, open, settling, answering or done.
	Phase string `json:"phase"`

	Text    string       `json:"text"`
	Media   *MediaRef    `json:"media,omitempty"`
	Example *ExampleView `json:"example,omitempty"`

	DailyDouble bool      `json:"dailyDouble"`
	Intro       *MediaRef `json:"intro,omitempty"`
	DDTeam      *TeamRef  `json:"ddTeam,omitempty"`
	DDWager     *int      `json:"ddWager,omitempty"`

	OpenSeq     int            `json:"openSeq"`
	BuzzersOpen bool           `json:"buzzersOpen"`
	DeadlineMs  int            `json:"deadlineMs,omitempty"`
	WindowMs    int            `json:"windowMs,omitempty"`
	TimedOut    bool           `json:"timedOut"`
	Answering   *TeamRef       `json:"answering,omitempty"`
	Queue       []TeamRef      `json:"queue"`
	LockedOut   []TeamRef      `json:"lockedOut"`
	Judgments   []JudgmentView `json:"judgments"`

	Revealed bool   `json:"revealed"`
	Answer   string `json:"answer,omitempty"`
}

// BuzzerView is what a contestant's buzzer button shows.
type BuzzerView struct {
	// noTeam, idle, closed, open, waiting, answering, queued, lockedOut,
	// penalty, otherAnswering, done, dailyDouble.
	State     string `json:"state"`
	PenaltyMs int    `json:"penaltyMs,omitempty"`
	Position  int    `json:"position,omitempty"`
}

// FinalTeamView is one team's Final Jeopardy progress.
type FinalTeamView struct {
	Team       TeamRef  `json:"team"`
	WagerSet   bool     `json:"wagerSet"`
	HasDrawing bool     `json:"hasDrawing"`
	Shown      bool     `json:"shown"`
	Outcome    string   `json:"outcome,omitempty"`
	Wager      *int     `json:"wager,omitempty"`
	Strokes    []Stroke `json:"strokes,omitempty"`
}

// FinalMine is the contestant's own team in Final Jeopardy.
type FinalMine struct {
	Wager    int      `json:"wager"`
	WagerSet bool     `json:"wagerSet"`
	MaxWager int      `json:"maxWager"`
	Strokes  []Stroke `json:"strokes"`
	CanWager bool     `json:"canWager"`
	CanDraw  bool     `json:"canDraw"`
	Outcome  string   `json:"outcome,omitempty"`
}

// FinalView is Final Jeopardy as everyone sees it.
type FinalView struct {
	Phase      string          `json:"phase"`
	Category   string          `json:"category,omitempty"`
	Text       string          `json:"text,omitempty"`
	Media      *MediaRef       `json:"media,omitempty"`
	DeadlineMs int             `json:"deadlineMs,omitempty"`
	TotalMs    int             `json:"totalMs,omitempty"`
	Answer     string          `json:"answer,omitempty"`
	Teams      []FinalTeamView `json:"teams"`
	Showing    *FinalTeamView  `json:"showing,omitempty"`
	Mine       *FinalMine      `json:"mine,omitempty"`
}

// MeView is the contestant themselves.
type MeView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	TeamID string `json:"teamId,omitempty"`
}

// PublicView is sent to the TV and to contestants.
type PublicView struct {
	Role     string            `json:"role"`
	Version  int64             `json:"version"`
	Title    string            `json:"title"`
	Screen   string            `json:"screen"`
	Teams    []TeamView        `json:"teams"`
	Board    *BoardView        `json:"board,omitempty"`
	Clue     *ClueView         `json:"clue,omitempty"`
	Final    *FinalView        `json:"final,omitempty"`
	Sounds   map[string]string `json:"sounds,omitempty"`
	MaxTeams int               `json:"maxTeams"`
	Locked   bool              `json:"teamsLocked"`

	Me     *MeView     `json:"me,omitempty"`
	Buzzer *BuzzerView `json:"buzzer,omitempty"`
	DDMax  int         `json:"ddMax,omitempty"`
}

func msUntil(now, t time.Time) int {
	if t.IsZero() {
		return 0
	}
	return max(int(t.Sub(now)/time.Millisecond), 1)
}

func teamRef(s *State, id string) TeamRef { return TeamRef{ID: id, Name: teamName(s, id)} }

func teamRefs(s *State, ids []string) []TeamRef {
	out := []TeamRef{}
	for _, id := range ids {
		out = append(out, teamRef(s, id))
	}
	return out
}

func teamViews(s *State, p Presence) []TeamView {
	scores := Scores(s)
	out := []TeamView{}
	for _, t := range s.Teams {
		tv := TeamView{ID: t.ID, Name: t.Name, Score: scores[t.ID], Control: s.ControlTeam == t.ID, Members: []MemberView{}}
		for _, m := range teamMembers(s, t.ID) {
			tv.Members = append(tv.Members, MemberView{ID: m.ID, Name: m.Name, Online: p.PlayerOnline(m.ID) > 0})
		}
		out = append(out, tv)
	}
	return out
}

func boardView(s *State) *BoardView {
	if len(s.Rounds) == 0 {
		return nil
	}
	r := s.Rounds[s.CurrentRound]
	b := &BoardView{RoundIdx: s.CurrentRound, RoundName: r.Name, Kind: r.Kind, Categories: []CategoryView{}}
	for _, c := range r.Categories {
		cv := CategoryView{Revealed: c.Revealed, Squares: []SquareView{}}
		if c.Revealed {
			cv.Name = c.Name
		}
		for _, q := range c.Clues {
			cv.Squares = append(cv.Squares, SquareView{ID: q.ID, Value: q.Value, Played: q.Played, Active: s.Active != nil && s.Active.ClueID == q.ID})
		}
		b.Categories = append(b.Categories, cv)
	}
	return b
}

func cluePhase(a *ActiveClue) string {
	switch {
	case a.Stage == StageDailyDouble:
		return "dailyDouble"
	case a.Stage == StageDone:
		return "done"
	case a.Answering != "":
		return "answering"
	case a.Settling:
		return "settling"
	case a.BuzzersOpen:
		return "open"
	}
	return "reading"
}

// clueView builds the clue on screen. full includes everything a presenter
// needs: the response and the clue during a Daily Double's wager.
func clueView(s *State, now time.Time, full bool) *ClueView {
	a := s.Active
	clue := activeClue(s)
	if a == nil || clue == nil {
		return nil
	}
	cat := s.Rounds[a.RoundIdx].Categories[a.CatIdx]
	v := &ClueView{
		ID: a.ClueID, Category: cat.Name, Value: clue.Value, Stage: a.Stage, Phase: cluePhase(a),
		DailyDouble: clue.DailyDouble, OpenSeq: a.OpenSeq, BuzzersOpen: a.BuzzersOpen, TimedOut: a.TimedOut,
		DeadlineMs: msUntil(now, a.Deadline), WindowMs: s.Settings.BuzzWindowMs,
		Queue: teamRefs(s, a.Queue), LockedOut: teamRefs(s, a.LockedOut), Judgments: []JudgmentView{},
		Revealed: a.Revealed,
	}
	if a.Answering != "" {
		r := teamRef(s, a.Answering)
		v.Answering = &r
	}
	for _, j := range a.Judgments {
		v.Judgments = append(v.Judgments, JudgmentView{Team: teamRef(s, j.TeamID), Outcome: j.Outcome, Example: j.Example})
	}
	if a.DD != nil {
		addDailyDouble(v, s, clue, full)
	}
	if a.Stage != StageDailyDouble || full {
		addClueContent(v, s, clue)
	}
	if full || a.Revealed {
		v.Answer = clueAnswer(clue, a.Example)
	}
	return v
}

// clueAnswer is the correct response, to the example that's up in a series.
func clueAnswer(clue *Clue, example int) string {
	if n := len(clue.Examples); n > 0 {
		return clue.Examples[min(example, n-1)].Answer
	}
	return clue.Answer
}

// addDailyDouble adds the team and, once it may be seen, the wager.
func addDailyDouble(v *ClueView, s *State, clue *Clue, full bool) {
	a := s.Active
	if a.DD.TeamID != "" {
		r := teamRef(s, a.DD.TeamID)
		v.DDTeam = &r
	}
	if a.DD.WagerSet && (full || a.Stage != StageDailyDouble) {
		w := a.DD.Wager
		v.DDWager = &w
	}
	if a.Stage == StageDailyDouble {
		v.Intro = mediaRef(s, clue.IntroMediaID)
	}
}

// addClueContent adds the clue itself, and the example that's up.
func addClueContent(v *ClueView, s *State, clue *Clue) {
	a := s.Active
	v.Text = clue.Text
	v.Media = mediaRef(s, clue.MediaID)
	if n := len(clue.Examples); n > 0 {
		e := clue.Examples[min(a.Example, n-1)]
		v.Example = &ExampleView{Index: a.Example, Count: n, Text: e.Text, Media: mediaRef(s, e.MediaID)}
	}
}

func buzzerView(s *State, now time.Time, p *Player) *BuzzerView {
	if p == nil {
		return nil
	}
	if p.TeamID == "" {
		return &BuzzerView{State: "noTeam"}
	}
	a := s.Active
	if a == nil {
		return &BuzzerView{State: "idle"}
	}
	if until, ok := a.Penalties[p.ID]; ok && now.Before(until) && a.Stage == StagePlay {
		return &BuzzerView{State: "penalty", PenaltyMs: msUntil(now, until)}
	}
	return teamBuzzer(a, p.TeamID)
}

// teamBuzzer is the buzzer of a player on team, without a penalty.
func teamBuzzer(a *ActiveClue, team string) *BuzzerView {
	switch {
	case a.Stage == StageDailyDouble:
		return &BuzzerView{State: "dailyDouble"}
	case a.Stage == StageDone:
		return &BuzzerView{State: "done"}
	case a.Answering == team:
		return &BuzzerView{State: "answering"}
	case contains(a.LockedOut, team):
		return &BuzzerView{State: "lockedOut"}
	case contains(a.Queue, team):
		return &BuzzerView{State: "queued", Position: slices.Index(a.Queue, team) + 1}
	case a.DD != nil:
		return &BuzzerView{State: "otherAnswering"}
	case a.BuzzersOpen:
		return &BuzzerView{State: "open"}
	case a.Answering != "":
		return &BuzzerView{State: "otherAnswering"}
	}
	return &BuzzerView{State: "closed"}
}

func phaseAtLeast(phase, want string) bool {
	return slices.Index(finalOrder, phase) >= slices.Index(finalOrder, want)
}

func finalView(s *State, now time.Time, p *Player) *FinalView {
	f := s.Final
	fc := finalClue(s)
	if f == nil || fc == nil || s.Screen != ScreenFinal {
		return nil
	}
	v := &FinalView{Phase: f.Phase, DeadlineMs: msUntil(now, f.Deadline), TotalMs: s.Settings.FinalSeconds * 1000, Teams: []FinalTeamView{}}
	addFinalClue(v, s, fc)
	for _, t := range s.Teams {
		if ft, ok := f.Teams[t.ID]; ok {
			tv := finalTeamView(s, t.ID, ft)
			tv.Strokes = nil
			v.Teams = append(v.Teams, tv)
		}
	}
	if ft, ok := f.Teams[f.Showing]; ok && f.Phase == FinalReveal {
		sv := finalTeamView(s, f.Showing, ft)
		v.Showing = &sv
	}
	if p != nil {
		v.Mine = finalMine(s, p.TeamID)
	}
	return v
}

// addFinalClue adds as much of the Final clue as its phase shows.
func addFinalClue(v *FinalView, s *State, fc *FinalClue) {
	f := s.Final
	if phaseAtLeast(f.Phase, FinalCategory) {
		v.Category = fc.Category
	}
	if phaseAtLeast(f.Phase, FinalClueUp) {
		v.Text = fc.Text
		v.Media = mediaRef(s, fc.MediaID)
	}
	if f.AnswerRevealed {
		v.Answer = fc.Answer
	}
}

// finalTeamView is a team's Final as anyone may see it: the drawing once
// shown, the wager once judged.
func finalTeamView(s *State, id string, ft *FinalTeam) FinalTeamView {
	tv := FinalTeamView{Team: teamRef(s, id), WagerSet: ft.WagerSet, HasDrawing: len(ft.Strokes) > 0, Shown: ft.Shown, Outcome: ft.Outcome}
	if ft.Shown {
		tv.Strokes = ft.Strokes
	}
	if ft.Outcome != "" {
		w := ft.Wager
		tv.Wager = &w
	}
	return tv
}

// finalMine is a team's own Final, for its players.
func finalMine(s *State, team string) *FinalMine {
	f := s.Final
	ft, ok := f.Teams[team]
	if team == "" || !ok {
		return nil
	}
	m := &FinalMine{
		Wager: ft.Wager, WagerSet: ft.WagerSet, MaxWager: MaxFinalWager(s, team), Strokes: ft.Strokes,
		CanWager: f.Phase == FinalCategory, CanDraw: f.Phase == FinalClueUp, Outcome: ft.Outcome,
	}
	if m.Strokes == nil {
		m.Strokes = []Stroke{}
	}
	return m
}

func soundURLs(s *State) map[string]string {
	out := map[string]string{}
	for slot, id := range s.Sounds {
		if m := mediaRef(s, id); m != nil {
			out[slot] = m.URL
		}
	}
	return out
}

func (g *Game) publicView(s *State, role string, p *Player, pr Presence) *PublicView {
	now := g.clock.Now()
	v := &PublicView{
		Role: role, Version: s.Version, Title: s.Title, Screen: s.Screen, Teams: teamViews(s, pr),
		Board: boardView(s), Clue: clueView(s, now, false), Final: finalView(s, now, p),
		MaxTeams: s.Settings.MaxTeams, Locked: s.Settings.TeamChangesLocked,
	}
	if role == RoleTV {
		v.Sounds = soundURLs(s)
	}
	if p != nil {
		v.Me = &MeView{ID: p.ID, Name: p.Name, TeamID: p.TeamID}
		v.Buzzer = buzzerView(s, now, p)
		if a := s.Active; a != nil && a.DD != nil && a.DD.TeamID == p.TeamID && a.Stage == StageDailyDouble {
			v.DDMax = MaxDailyDoubleWager(s, p.TeamID)
		}
	}
	return v
}

// PlayerAdmin is a player as presenters see them.
type PlayerAdmin struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	TeamID     string    `json:"teamId,omitempty"`
	Devices    int       `json:"devices"`
	Online     int       `json:"online"`
	ClaimCount int       `json:"claimCount"`
	JoinedAt   time.Time `json:"joinedAt"`
}

// PresenterView is everything, for the presenters.
type PresenterView struct {
	*State
	Role       string          `json:"role"`
	Players    []PlayerAdmin   `json:"players"`
	Scores     map[string]int  `json:"scores"`
	TeamViews  []TeamView      `json:"teamViews"`
	Clue       *ClueView       `json:"clue,omitempty"`
	FinalTeams []FinalTeamView `json:"finalTeams,omitempty"`
	FinalView  *FinalView      `json:"finalView,omitempty"`
	FinalMax   map[string]int  `json:"finalMax,omitempty"`
	DDMax      int             `json:"ddMax,omitempty"`
	TVs        int             `json:"tvs"`
	Presenters []string        `json:"presenters"`
	BuzzLog    []BuzzLogView   `json:"buzzLog"`
	Me         string          `json:"me"`
	Eligible   int             `json:"eligible"`
}

// BuzzLogView is one buzz on the active clue, for the presenters.
type BuzzLogView struct {
	Player     string  `json:"player"`
	Team       string  `json:"team"`
	ElapsedMs  float64 `json:"elapsedMs"`
	ReactionMs float64 `json:"reactionMs"`
	RankMs     float64 `json:"rankMs"`
	Rejected   string  `json:"rejected,omitempty"`
	OpenSeq    int     `json:"openSeq"`
}

func (g *Game) presenterView(s *State, me string, pr Presence) *PresenterView {
	now := g.clock.Now()
	v := &PresenterView{
		State: withArrays(s), Role: RolePresenter, Scores: Scores(s), TeamViews: teamViews(s, pr),
		Clue: clueView(s, now, true), TVs: pr.TVs(), Presenters: pr.Presenters(), BuzzLog: []BuzzLogView{}, Me: me,
		Players: playerAdmins(s, pr),
	}
	if a := s.Active; a != nil {
		v.Eligible = eligibleTeams(s, a)
		v.BuzzLog = buzzLog(s, a)
		if a.DD != nil && a.DD.TeamID != "" {
			v.DDMax = MaxDailyDoubleWager(s, a.DD.TeamID)
		}
	}
	if f := s.Final; f != nil {
		v.FinalMax = map[string]int{}
		v.FinalView = finalView(s, now, nil)
		for _, t := range s.Teams {
			v.FinalMax[t.ID] = MaxFinalWager(s, t.ID)
			if ft, ok := f.Teams[t.ID]; ok {
				w := ft.Wager
				v.FinalTeams = append(v.FinalTeams, FinalTeamView{Team: teamRef(s, t.ID), WagerSet: ft.WagerSet, HasDrawing: len(ft.Strokes) > 0, Shown: ft.Shown, Outcome: ft.Outcome, Wager: &w, Strokes: ft.Strokes})
			}
		}
	}
	return v
}

// withArrays copies s with its lists never nil: pages read them as arrays,
// and a nil slice would arrive as null.
func withArrays(s *State) *State {
	c := *s
	if c.Teams == nil {
		c.Teams = []*Team{}
	}
	if c.Ledger == nil {
		c.Ledger = []ScoreEntry{}
	}
	if c.Log == nil {
		c.Log = []LogEntry{}
	}
	if c.Rounds == nil {
		c.Rounds = []Round{}
	}
	return &c
}

func playerAdmins(s *State, pr Presence) []PlayerAdmin {
	out := []PlayerAdmin{}
	for _, p := range s.Players {
		out = append(out, PlayerAdmin{ID: p.ID, Name: p.Name, TeamID: p.TeamID, Devices: len(p.TokenHash), Online: pr.PlayerOnline(p.ID), ClaimCount: p.ClaimCount, JoinedAt: p.JoinedAt})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func buzzLog(s *State, a *ActiveClue) []BuzzLogView {
	out := []BuzzLogView{}
	for _, b := range a.Buzzes {
		name := "?"
		if p := findPlayer(s, b.PlayerID); p != nil {
			name = p.Name
		}
		out = append(out, BuzzLogView{Player: name, Team: teamName(s, b.TeamID), ElapsedMs: b.ElapsedMs, ReactionMs: b.ReactionMs, RankMs: b.RankMs, Rejected: b.Rejected, OpenSeq: b.OpenSeq})
	}
	return out
}

// ViewJSON renders what one connection is sent. playerID is the contestant's
// player, if they have joined; me is the presenter's name.
func (g *Game) ViewJSON(role, playerID, me string, pr Presence) ([]byte, int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.s
	var v any
	switch role {
	case RolePresenter:
		v = g.presenterView(s, me, pr)
	case RoleTV:
		v = g.publicView(s, RoleTV, nil, pr)
	default:
		v = g.publicView(s, RoleContestant, findPlayer(s, playerID), pr)
	}
	b, err := json.Marshal(map[string]any{"type": "state", "state": v})
	if err != nil {
		return nil, 0, fmt.Errorf("encode view: %w", err)
	}
	return b, s.Version, nil
}
