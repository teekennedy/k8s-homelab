package server

import (
	"encoding/json"
	"errors"
	"fmt"

	"git.msng.to/teekennedy/k8s-homelab/jeopardy/game"
)

// msg is every message a page can send; each type uses some of the fields.
type msg struct {
	Type string `json:"type"`
	// Echoed in the reply so the page can match errors to what it sent.
	Ref int `json:"ref"`

	Token    string `json:"token"`
	Name     string `json:"name"`
	TeamID   string `json:"teamId"`
	PlayerID string `json:"playerId"`
	FromID   string `json:"fromId"`
	IntoID   string `json:"intoId"`
	ClueID   string `json:"clueId"`
	EntryID  string `json:"entryId"`
	Outcome  string `json:"outcome"`
	Reason   string `json:"reason"`
	Screen   string `json:"screen"`
	Phase    string `json:"phase"`
	Slot     string `json:"slot"`
	MediaID  string `json:"mediaId"`

	Amount   int  `json:"amount"`
	Index    int  `json:"index"`
	Round    int  `json:"round"`
	Category int  `json:"category"`
	OpenSeq  int  `json:"openSeq"`
	Revealed bool `json:"revealed"`
	Keep     bool `json:"keep"`

	Reaction *float64       `json:"reactionMs"`
	Points   []int          `json:"points"`
	Settings *game.Settings `json:"settings"`
	Board    *game.BoardDoc `json:"board"`
}

// userError is a refusal from this package worth showing, like game.UserError.
type userError string

func (e userError) Error() string       { return string(e) }
func (e userError) UserMessage() string { return string(e) }

// userMessage returns the text for the person who asked, if err is a refusal
// meant for them rather than a failure.
func userMessage(err error) (string, bool) {
	var um interface{ UserMessage() string }
	if errors.As(err, &um) {
		return um.UserMessage(), true
	}
	return "", false
}

func (c *Conn) reply(ref int, err error) {
	if err == nil {
		c.sendJSON(map[string]any{"type": "ok", "ref": ref})
		return
	}
	var taken *game.NameTakenError
	if errors.As(err, &taken) {
		c.sendJSON(map[string]any{"type": "nameTaken", "ref": ref, "name": taken.Name})
		return
	}
	text, ok := userMessage(err)
	if !ok {
		text = "Something went wrong; try again."
		c.hub.log.Error("action failed", "err", err)
	}
	c.sendJSON(map[string]any{"type": "error", "ref": ref, "text": text})
}

// handleContestant runs a message from a phone or the TV.
func (s *Server) handleContestant(c *Conn, data []byte) {
	var m msg
	if json.Unmarshal(data, &m) != nil || c.role == game.RoleTV {
		return
	}
	if s.handleSession(c, &m) {
		return
	}
	me := c.player()
	if me == "" {
		c.reply(m.Ref, userError("Join the game first."))
		return
	}
	if m.Type == "buzz" {
		reaction := -1.0
		if m.Reaction != nil && *m.Reaction >= 0 {
			reaction = *m.Reaction
		}
		res := s.game.Buzz(me, m.OpenSeq, reaction, c.rtt())
		c.sendJSON(map[string]any{"type": "buzzResult", "ref": m.Ref, "result": res})
		return
	}
	if act, ok := playerActions[m.Type]; ok {
		c.reply(m.Ref, act(s.game, me, &m))
	}
}

// handleSession runs the messages that bind a device to a player, and
// reports whether m was one of them.
func (s *Server) handleSession(c *Conn, m *msg) bool {
	g := s.game
	switch m.Type {
	case "hello":
		// Resume a device that joined before.
		id, ok := g.PlayerForToken(m.Token)
		if !ok {
			c.sendJSON(map[string]any{"type": "welcome"})
			return true
		}
		c.setPlayer(id, m.Token)
		c.sendJSON(map[string]any{"type": "welcome", "playerId": id})
	case "join", "claim":
		join := g.Join
		if m.Type == "claim" {
			join = g.Claim
		}
		id, tok, err := join(m.Name)
		if err != nil {
			c.reply(m.Ref, err)
			return true
		}
		c.setPlayer(id, tok)
		c.sendJSON(map[string]any{"type": "token", "ref": m.Ref, "token": tok, "playerId": id})
	case "signOut":
		c.setPlayer("", "")
	default:
		return false
	}
	c.hub.forcePush(c)
	c.hub.presenceChanged()
	return true
}

// playerActions are what a joined player can do, by message type.
var playerActions = map[string]func(g *game.Game, me string, m *msg) error{
	"createTeam":   func(g *game.Game, me string, m *msg) error { return g.CreateTeam(me, m.Name) },
	"joinTeam":     func(g *game.Game, me string, m *msg) error { return g.JoinTeam(me, m.TeamID) },
	"leaveTeam":    func(g *game.Game, me string, _ *msg) error { return g.LeaveTeam(me) },
	"ddWager":      func(g *game.Game, me string, m *msg) error { return g.SetDailyDoubleWager("", me, m.Amount) },
	"finalWager":   func(g *game.Game, me string, m *msg) error { return g.SetFinalWager("", me, "", m.Amount) },
	"stroke":       func(g *game.Game, me string, m *msg) error { return g.AddStroke(me, m.Points) },
	"undoStroke":   func(g *game.Game, me string, _ *msg) error { return g.UndoStroke(me) },
	"clearDrawing": func(g *game.Game, me string, _ *msg) error { return g.ClearDrawing(me) },
}

// presenterAction runs one presenter message; by names the presenter.
type presenterAction func(g *game.Game, c *Conn, by string, m *msg) error

var presenterActions = map[string]presenterAction{
	// The board.
	"setRound":  func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SetRound(by, m.Round) },
	"setScreen": func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SetScreen(by, m.Screen) },
	"revealCategory": func(g *game.Game, _ *Conn, by string, m *msg) error {
		return g.RevealCategory(by, m.Round, m.Category, m.Revealed)
	},
	"setPlayed":  func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SetPlayed(by, m.ClueID, m.Revealed) },
	"resetRound": func(g *game.Game, _ *Conn, by string, m *msg) error { return g.ResetRound(by, m.Round) },
	"setBoard":   setBoard,
	"newGame":    func(g *game.Game, _ *Conn, by string, m *msg) error { return g.NewGame(by, m.Keep) },
	// The clue.
	"selectClue":   func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SelectClue(by, m.ClueID) },
	"ddTeam":       func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SetDailyDoubleTeam(by, m.TeamID) },
	"ddWager":      func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SetDailyDoubleWager(by, "", m.Amount) },
	"ddShow":       func(g *game.Game, _ *Conn, by string, _ *msg) error { return g.ShowDailyDouble(by) },
	"openBuzzers":  func(g *game.Game, _ *Conn, by string, m *msg) error { return g.OpenBuzzers(by, m.ClueID) },
	"closeBuzzers": func(g *game.Game, _ *Conn, by string, _ *msg) error { return g.CloseBuzzers(by) },
	"clearBuzzes":  func(g *game.Game, _ *Conn, by string, _ *msg) error { return g.ClearBuzzes(by) },
	"judge": func(g *game.Game, _ *Conn, by string, m *msg) error {
		return g.Judge(by, m.ClueID, m.TeamID, m.Outcome)
	},
	"undo":       func(g *game.Game, _ *Conn, by string, m *msg) error { return g.Undo(by, m.ClueID) },
	"setExample": func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SetExample(by, m.Index) },
	"reveal":     func(g *game.Game, _ *Conn, by string, m *msg) error { return g.RevealAnswer(by, m.Revealed) },
	"finishClue": func(g *game.Game, _ *Conn, by string, _ *msg) error { return g.FinishClue(by) },
	"cancelClue": func(g *game.Game, _ *Conn, by string, _ *msg) error { return g.CancelClue(by) },
	// Final Jeopardy.
	"finalPhase": func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SetFinalPhase(by, m.Phase) },
	"finalWager": func(g *game.Game, _ *Conn, by string, m *msg) error {
		return g.SetFinalWager(by, "", m.TeamID, m.Amount)
	},
	"finalShow":   func(g *game.Game, _ *Conn, by string, m *msg) error { return g.ShowFinalTeam(by, m.TeamID) },
	"finalJudge":  func(g *game.Game, _ *Conn, by string, m *msg) error { return g.JudgeFinal(by, m.TeamID, m.Outcome) },
	"finalReveal": func(g *game.Game, _ *Conn, by string, m *msg) error { return g.RevealFinalAnswer(by, m.Revealed) },
	// Teams and players.
	"addTeam": func(g *game.Game, _ *Conn, by string, m *msg) error {
		if _, err := g.AddTeam(by, m.Name); err != nil {
			return fmt.Errorf("add team: %w", err)
		}
		return nil
	},
	"renameTeam": func(g *game.Game, _ *Conn, by string, m *msg) error { return g.RenameTeam(by, m.TeamID, m.Name) },
	"deleteTeam": func(g *game.Game, _ *Conn, by string, m *msg) error { return g.DeleteTeam(by, m.TeamID) },
	"mergeTeams": func(g *game.Game, _ *Conn, by string, m *msg) error {
		return g.MergeTeams(by, m.FromID, m.IntoID, m.Keep)
	},
	"movePlayer":    func(g *game.Game, _ *Conn, by string, m *msg) error { return g.MovePlayer(by, m.PlayerID, m.TeamID) },
	"renamePlayer":  func(g *game.Game, _ *Conn, by string, m *msg) error { return g.RenamePlayer(by, m.PlayerID, m.Name) },
	"removePlayer":  func(g *game.Game, _ *Conn, by string, m *msg) error { return g.RemovePlayer(by, m.PlayerID) },
	"signOutPlayer": func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SignOutPlayer(by, m.PlayerID) },
	"mergePlayers":  func(g *game.Game, _ *Conn, by string, m *msg) error { return g.MergePlayers(by, m.FromID, m.IntoID) },
	"setSettings": func(g *game.Game, _ *Conn, by string, m *msg) error {
		if m.Settings == nil {
			return errNoSettings
		}
		return g.SetSettings(by, *m.Settings)
	},
	"adjustScore": func(g *game.Game, _ *Conn, by string, m *msg) error {
		return g.AdjustScore(by, m.TeamID, m.Amount, m.Reason)
	},
	"deleteEntry": func(g *game.Game, _ *Conn, by string, m *msg) error { return g.DeleteEntry(by, m.EntryID) },
	"setControl":  func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SetControl(by, m.TeamID) },
	// The TV.
	"setSound":  func(g *game.Game, _ *Conn, by string, m *msg) error { return g.SetSound(by, m.Slot, m.MediaID) },
	"playSound": func(g *game.Game, _ *Conn, _ string, m *msg) error { return g.PlaySound(m.Slot) },
	"reloadTVs": func(g *game.Game, _ *Conn, _ string, _ *msg) error {
		g.ReloadTVs()
		return nil
	},
}

var (
	errNoBoard    error = userError("No board sent.")
	errNoSettings error = userError("No settings sent.")
)

func setBoard(g *game.Game, c *Conn, by string, m *msg) error {
	if m.Board == nil {
		return errNoBoard
	}
	dropped, err := g.SetBoard(by, *m.Board)
	if err != nil {
		return fmt.Errorf("set board: %w", err)
	}
	if dropped > 0 {
		c.sendJSON(map[string]any{"type": "toast", "text": "Some files the board referred to don't exist and were removed."})
	}
	return nil
}

// handlePresenter runs a message from a presenter's page.
func (s *Server) handlePresenter(c *Conn, data []byte) {
	var m msg
	if json.Unmarshal(data, &m) != nil {
		return
	}
	act, ok := presenterActions[m.Type]
	if !ok {
		c.reply(m.Ref, userError("Unknown action "+m.Type+"."))
		return
	}
	c.reply(m.Ref, act(s.game, c, c.user, &m))
}
