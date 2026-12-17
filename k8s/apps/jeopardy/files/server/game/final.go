package game

import (
	"slices"
	"time"
)

const (
	maxStrokes      = 400
	maxStrokePoints = 2000 // x,y pairs
)

func (g *Game) startFinal(s *State) {
	s.Screen = ScreenFinal
	if s.Final != nil && s.Final.RoundIdx == s.CurrentRound {
		g.ensureFinalTeams(s)
		return
	}
	s.Final = &FinalState{RoundIdx: s.CurrentRound, Phase: FinalIntro, Teams: map[string]*FinalTeam{}}
	g.ensureFinalTeams(s)
}

func (g *Game) ensureFinalTeams(s *State) {
	for _, t := range s.Teams {
		if _, ok := s.Final.Teams[t.ID]; !ok {
			s.Final.Teams[t.ID] = &FinalTeam{}
		}
	}
}

func finalClue(s *State) *FinalClue {
	if s.Final == nil || s.Final.RoundIdx >= len(s.Rounds) {
		return nil
	}
	return s.Rounds[s.Final.RoundIdx].Final
}

// MaxFinalWager is the team's score, or 0 if it has none.
func MaxFinalWager(s *State, teamID string) int { return max(Scores(s)[teamID], 0) }

// SetFinalPhase moves Final Jeopardy one step forward or back.
func (g *Game) SetFinalPhase(by, phase string) error {
	return g.change(func(s *State) ([]Event, error) {
		f := s.Final
		if f == nil || s.Screen != ScreenFinal {
			return nil, userErr("Final Jeopardy hasn't started.")
		}
		from, to := slices.Index(finalOrder, f.Phase), slices.Index(finalOrder, phase)
		if to < 0 {
			return nil, userErr("Unknown phase.")
		}
		if to > from+1 {
			return nil, userErr("One step at a time.")
		}
		if g.finalTimer != nil {
			g.finalTimer.Stop()
			g.finalTimer = nil
		}
		g.ensureFinalTeams(s)
		f.Phase = phase
		f.Deadline = time.Time{}
		var evs []Event
		switch phase {
		case FinalCategory:
			evs = append(evs, Event{Type: "sound", Sound: "category", Role: "tv"})
		case FinalClueUp:
			if secs := s.Settings.FinalSeconds; secs > 0 {
				d := time.Duration(secs) * time.Second
				f.Deadline = g.clock.Now().Add(d)
				round := f.RoundIdx
				g.finalTimer = g.clock.AfterFunc(d, func() { g.finalExpired(round) })
			}
			evs = append(evs, Event{Type: "sound", Sound: "think", Role: "tv"})
		}
		g.logf(s, by, "moved Final Jeopardy to %s", phase)
		return evs, nil
	})
}

func (g *Game) finalExpired(round int) {
	_ = g.change(func(s *State) ([]Event, error) {
		f := s.Final
		if f == nil || f.RoundIdx != round || f.Phase != FinalClueUp {
			return nil, errNoop
		}
		f.Phase = FinalLocked
		f.Deadline = time.Time{}
		return []Event{{Type: "sound", Sound: "timesUp", Role: "tv"}}, nil
	})
}

// SetFinalWager records a team's wager. A contestant may only wager while the
// category is up; a presenter any time before the team is judged.
func (g *Game) SetFinalWager(by, playerID, teamID string, wager int) error {
	return g.change(func(s *State) ([]Event, error) {
		f := s.Final
		if f == nil {
			return nil, userErr("Final Jeopardy hasn't started.")
		}
		if playerID != "" {
			p := findPlayer(s, playerID)
			if p == nil || p.TeamID == "" {
				return nil, userErr("Join a team first.")
			}
			if f.Phase != FinalCategory {
				return nil, userErr("Wagers are closed.")
			}
			teamID = p.TeamID
			by = p.Name
		}
		if findTeam(s, teamID) == nil {
			return nil, userErr("No such team.")
		}
		g.ensureFinalTeams(s)
		ft := f.Teams[teamID]
		if ft.Outcome != "" {
			return nil, userErr("That team has been judged; undo the judgment first.")
		}
		limit := MaxFinalWager(s, teamID)
		if wager < 0 || wager > limit {
			return nil, userErr("Wager between 0 and %d.", limit)
		}
		ft.Wager = wager
		ft.WagerSet = true
		g.logf(s, by, "set %s's Final wager", teamName(s, teamID))
		return nil, nil
	})
}

func (g *Game) finalTeamOf(s *State, playerID string) (*Player, *FinalTeam, error) {
	f := s.Final
	if f == nil || f.Phase != FinalClueUp {
		return nil, nil, userErr("Responses are closed.")
	}
	p := findPlayer(s, playerID)
	if p == nil || p.TeamID == "" {
		return nil, nil, userErr("Join a team first.")
	}
	g.ensureFinalTeams(s)
	return p, f.Teams[p.TeamID], nil
}

// AddStroke adds a line to the team's drawn response. Points are x,y pairs
// from 0 to 1000.
func (g *Game) AddStroke(playerID string, points []int) error {
	return g.change(func(s *State) ([]Event, error) {
		p, ft, err := g.finalTeamOf(s, playerID)
		if err != nil {
			return nil, err
		}
		if len(points) < 2 || len(points)%2 != 0 || len(points) > 2*maxStrokePoints {
			return nil, userErr("That line can't be drawn.")
		}
		for _, v := range points {
			if v < 0 || v > 1000 {
				return nil, userErr("That line can't be drawn.")
			}
		}
		if len(ft.Strokes) >= maxStrokes {
			return nil, userErr("The drawing is full; clear some of it.")
		}
		ft.Strokes = append(ft.Strokes, Stroke{ID: NewID(), By: p.ID, Points: append([]int(nil), points...)})
		return nil, nil
	})
}

// UndoStroke removes the player's own last line.
func (g *Game) UndoStroke(playerID string) error {
	return g.change(func(s *State) ([]Event, error) {
		p, ft, err := g.finalTeamOf(s, playerID)
		if err != nil {
			return nil, err
		}
		for i := len(ft.Strokes) - 1; i >= 0; i-- {
			if ft.Strokes[i].By == p.ID {
				ft.Strokes = append(ft.Strokes[:i:i], ft.Strokes[i+1:]...)
				return nil, nil
			}
		}
		return nil, errNoop
	})
}

// ClearDrawing erases the team's whole response.
func (g *Game) ClearDrawing(playerID string) error {
	return g.change(func(s *State) ([]Event, error) {
		_, ft, err := g.finalTeamOf(s, playerID)
		if err != nil {
			return nil, err
		}
		ft.Strokes = nil
		return nil, nil
	})
}

// ShowFinalTeam puts a team's drawn response on the TV.
func (g *Game) ShowFinalTeam(by, teamID string) error {
	return g.change(func(s *State) ([]Event, error) {
		f := s.Final
		if f == nil || f.Phase != FinalReveal {
			return nil, userErr("Move Final Jeopardy to the reveal first.")
		}
		g.ensureFinalTeams(s)
		ft, ok := f.Teams[teamID]
		if !ok {
			return nil, userErr("No such team.")
		}
		f.Showing = teamID
		ft.Shown = true
		return nil, nil
	})
}

// JudgeFinal scores a team's Final response; judging again replaces the
// previous judgment, and an empty outcome undoes it.
func (g *Game) JudgeFinal(by, teamID, outcome string) error {
	return g.change(func(s *State) ([]Event, error) {
		f := s.Final
		if f == nil || f.Phase != FinalReveal {
			return nil, userErr("Move Final Jeopardy to the reveal first.")
		}
		ft, ok := f.Teams[teamID]
		if !ok || findTeam(s, teamID) == nil {
			return nil, userErr("No such team.")
		}
		if !slices.Contains([]string{"", OutcomeCorrect, OutcomeIncorrect}, outcome) {
			return nil, userErr("Unknown judgment.")
		}
		removeEntry(s, ft.EntryID)
		ft.EntryID = ""
		ft.Outcome = outcome
		if outcome == "" {
			g.logf(s, by, "undid %s's Final judgment", teamName(s, teamID))
			return nil, nil
		}
		delta, sound := ft.Wager, "correct"
		if outcome == OutcomeIncorrect {
			delta, sound = -delta, "wrong"
		}
		if delta != 0 {
			e := ScoreEntry{ID: NewID(), TeamID: teamID, Delta: delta, Reason: "Final Jeopardy", At: g.clock.Now(), By: by}
			s.Ledger = append(s.Ledger, e)
			ft.EntryID = e.ID
		}
		f.Showing = teamID
		ft.Shown = true
		g.logf(s, by, "judged %s's Final %s", teamName(s, teamID), outcome)
		return []Event{{Type: "sound", Sound: sound, Role: "tv"}}, nil
	})
}

// RevealFinalAnswer shows the correct Final response on the TV.
func (g *Game) RevealFinalAnswer(by string, revealed bool) error {
	return g.change(func(s *State) ([]Event, error) {
		if s.Final == nil {
			return nil, userErr("Final Jeopardy hasn't started.")
		}
		s.Final.AnswerRevealed = revealed
		return nil, nil
	})
}
