// Package game holds the Jeopardy game state and every rule that changes it.
// All mutations go through *Game, which serialises them with one mutex, so the
// presenters, the contestants and the timers never race each other.
package game

import (
	"time"
)

// Round kinds.
const (
	KindBoard = "board"
	KindFinal = "final"
)

// Screens the TV can show when no clue is active.
const (
	ScreenLobby   = "lobby"
	ScreenBoard   = "board"
	ScreenFinal   = "final"
	ScreenResults = "results"
)

// Media is an uploaded image, video or audio file.
type Media struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"` // image, video or audio
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
}

// Example is one item of a clue that is played as a series, such as one
// picture of "Slop or not?". A wrong answer moves the clue to the next example
// for the next team in the buzz order.
type Example struct {
	Text    string `json:"text,omitempty"`
	MediaID string `json:"mediaId,omitempty"`
	Answer  string `json:"answer"`
}

// Clue is one square of the board.
type Clue struct {
	ID      string `json:"id"`
	Value   int    `json:"value"`
	Text    string `json:"text"`
	MediaID string `json:"mediaId,omitempty"`
	// The correct response. Never sent to contestants or the TV until revealed.
	Answer string `json:"answer"`
	// When set, the clue's text and media are a prompt shown above each example.
	Examples    []Example `json:"examples,omitempty"`
	DailyDouble bool      `json:"dailyDouble,omitempty"`
	// Played on the TV before the wager, e.g. a recorded introduction.
	IntroMediaID string `json:"introMediaId,omitempty"`
	// Runtime: the square is blank on the board.
	Played bool `json:"played,omitempty"`
}

// Category is one column of the board.
type Category struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Clues []Clue `json:"clues"`
	// Runtime: the presenter has introduced it. Hidden categories are blank.
	Revealed bool `json:"revealed,omitempty"`
}

// FinalClue is the Final Jeopardy clue.
type FinalClue struct {
	Category string `json:"category"`
	Text     string `json:"text"`
	MediaID  string `json:"mediaId,omitempty"`
	Answer   string `json:"answer"`
}

// Round is a board round or the Final round.
type Round struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Kind       string     `json:"kind"`
	Categories []Category `json:"categories,omitempty"`
	Final      *FinalClue `json:"final,omitempty"`
}

// Team is an ad hoc team. Its score is the sum of its ledger entries.
type Team struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

// Player is a contestant. Devices prove they are the player with a token,
// kept in the browser's local storage; only its hash is stored.
type Player struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	TeamID     string    `json:"teamId,omitempty"`
	TokenHash  []string  `json:"tokenHashes"`
	JoinedAt   time.Time `json:"joinedAt"`
	ClaimCount int       `json:"claimCount,omitempty"`
}

// ScoreEntry is one change to a team's score. Scores are only ever derived
// from the ledger, so any mistake can be fixed by removing or adding entries.
type ScoreEntry struct {
	ID     string    `json:"id"`
	TeamID string    `json:"teamId"`
	Delta  int       `json:"delta"`
	Reason string    `json:"reason"`
	ClueID string    `json:"clueId,omitempty"`
	At     time.Time `json:"at"`
	By     string    `json:"by,omitempty"`
}

// Settings are the presenter's game options.
type Settings struct {
	MaxTeams int `json:"maxTeams"`
	// Wrong answers subtract the clue's value, as on the show.
	DeductWrong bool `json:"deductWrong"`
	// Players may create, join and switch teams. New players can still join a
	// team while it is off; they just cannot switch or create one.
	TeamChangesLocked bool `json:"teamChangesLocked"`
	// After this long with no buzz the buzzers close with "time's up". 0 = never.
	BuzzWindowMs int `json:"buzzWindowMs"`
	// How long after the first buzz the server waits for faster buzzes still
	// on their way before naming the answering team.
	SettleMs int `json:"settleMs"`
	// A buzz before the buzzers open locks that player out for this long.
	EarlyPenaltyMs int `json:"earlyPenaltyMs"`
	// Rank buzzes by each phone's own reaction time (from seeing the buzzers
	// open to the tap) instead of by arrival, removing Wi-Fi latency.
	Compensate bool `json:"compensate"`
	// The most network latency a buzz may be credited with, on top of the
	// connection's measured round trip.
	CompensationSlackMs int `json:"compensationSlackMs"`
	// Final Jeopardy's thinking time. 0 = no timer.
	FinalSeconds int `json:"finalSeconds"`
}

// DefaultSettings returns the settings of a new game.
func DefaultSettings() Settings {
	return Settings{
		MaxTeams:            6,
		DeductWrong:         true,
		BuzzWindowMs:        0,
		SettleMs:            250,
		EarlyPenaltyMs:      250,
		Compensate:          true,
		CompensationSlackMs: 60,
		FinalSeconds:        30,
	}
}

// Buzz is one accepted or rejected buzz on the active clue.
type Buzz struct {
	PlayerID string    `json:"playerId"`
	TeamID   string    `json:"teamId"`
	OpenSeq  int       `json:"openSeq"`
	At       time.Time `json:"at"`
	// Milliseconds from the buzzers opening on the server to the buzz arriving.
	ElapsedMs float64 `json:"elapsedMs"`
	// The phone's own measurement, from seeing the buzzers open to the tap.
	// Negative if the phone did not send one.
	ReactionMs float64 `json:"reactionMs"`
	// What the queue is sorted by.
	RankMs float64 `json:"rankMs"`
	// Why it was not queued: early, penalty, lockedOut, duplicate.
	Rejected string `json:"rejected,omitempty"`
}

// Judgment is one answer the presenter judged on the active clue.
type Judgment struct {
	TeamID  string `json:"teamId"`
	Outcome string `json:"outcome"` // correct, incorrect, pass
	EntryID string `json:"entryId,omitempty"`
	Example int    `json:"example"`
	// What undoing it restores.
	PrevControl string `json:"prevControl,omitempty"`
	Advanced    bool   `json:"advanced,omitempty"`
	Reopened    bool   `json:"reopened,omitempty"`
	By          string `json:"by,omitempty"`
}

// Clue stages.
const (
	StageDailyDouble = "dailyDouble"
	StagePlay        = "play"
	StageDone        = "done"
)

// Judgment outcomes.
const (
	OutcomeCorrect   = "correct"
	OutcomeIncorrect = "incorrect"
	OutcomePass      = "pass"
)

// DailyDouble is the state of a Daily Double clue.
type DailyDouble struct {
	TeamID   string `json:"teamId,omitempty"`
	Wager    int    `json:"wager"`
	WagerSet bool   `json:"wagerSet"`
}

// ActiveClue is the clue on screen.
type ActiveClue struct {
	ClueID   string `json:"clueId"`
	RoundIdx int    `json:"roundIdx"`
	CatIdx   int    `json:"catIdx"`
	ClueIdx  int    `json:"clueIdx"`
	Stage    string `json:"stage"`
	Example  int    `json:"example"`

	BuzzersOpen bool      `json:"buzzersOpen"`
	OpenSeq     int       `json:"openSeq"`
	OpenedAt    time.Time `json:"openedAt"`
	// Zero when the buzz window has no time limit.
	Deadline time.Time `json:"deadline"`
	TimedOut bool      `json:"timedOut,omitempty"`
	// Between the first buzz and naming the answering team.
	Settling bool `json:"settling,omitempty"`

	Buzzes    []Buzz               `json:"buzzes"`
	Queue     []string             `json:"queue"`
	Answering string               `json:"answering,omitempty"`
	LockedOut []string             `json:"lockedOut"`
	Penalties map[string]time.Time `json:"penalties,omitempty"`
	Judgments []Judgment           `json:"judgments"`
	Revealed  bool                 `json:"revealed"`
	DD        *DailyDouble         `json:"dd,omitempty"`
}

// Final phases, in order.
const (
	FinalIntro    = "intro"
	FinalCategory = "category"
	FinalClueUp   = "clue"
	FinalLocked   = "locked"
	FinalReveal   = "reveal"
)

var finalOrder = []string{FinalIntro, FinalCategory, FinalClueUp, FinalLocked, FinalReveal}

// Point coordinates are 0..1000 across the drawing box, x then y.
type Stroke struct {
	ID     string `json:"id"`
	By     string `json:"by"`
	Points []int  `json:"points"`
}

// FinalTeam is one team's Final Jeopardy wager and drawn response.
type FinalTeam struct {
	Wager    int      `json:"wager"`
	WagerSet bool     `json:"wagerSet"`
	Strokes  []Stroke `json:"strokes"`
	// Shown on the TV: the response, then the wager and the judgment.
	Shown   bool   `json:"shown,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	EntryID string `json:"entryId,omitempty"`
}

// FinalState is the Final round in progress.
type FinalState struct {
	RoundIdx int                   `json:"roundIdx"`
	Phase    string                `json:"phase"`
	Deadline time.Time             `json:"deadline"`
	Teams    map[string]*FinalTeam `json:"teams"`
	// The team whose response the TV shows.
	Showing        string `json:"showing,omitempty"`
	AnswerRevealed bool   `json:"answerRevealed,omitempty"`
}

// LogEntry records presenter actions and notable contestant ones.
type LogEntry struct {
	At   time.Time `json:"at"`
	By   string    `json:"by,omitempty"`
	Text string    `json:"text"`
}

// State is everything that is persisted.
type State struct {
	Version      int64            `json:"version"`
	Settings     Settings         `json:"settings"`
	Title        string           `json:"title"`
	Rounds       []Round          `json:"rounds"`
	CurrentRound int              `json:"currentRound"`
	Screen       string           `json:"screen"`
	Teams        []*Team          `json:"teams"`
	Players      []*Player        `json:"players"`
	Ledger       []ScoreEntry     `json:"ledger"`
	ControlTeam  string           `json:"controlTeam,omitempty"`
	Active       *ActiveClue      `json:"active,omitempty"`
	Final        *FinalState      `json:"final,omitempty"`
	Media        map[string]Media `json:"media"`
	// Sound slot → media ID, replacing the built-in synthesized sound.
	Sounds map[string]string `json:"sounds"`
	Log    []LogEntry        `json:"log"`
}

// Sound slots the TV plays.
var SoundSlots = []string{"boardFill", "category", "dailyDouble", "buzz", "timesUp", "think", "correct", "wrong"}

const maxLog = 300
