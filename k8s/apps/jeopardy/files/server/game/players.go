package game

// Players and teams: what contestants do from their phones and what the
// presenters can fix.

// NameTakenError means another player already has the name; the device may
// claim it instead.
type NameTakenError struct{ Name string }

func (e *NameTakenError) Error() string { return "the name " + e.Name + " is taken" }

// EventRevalidate makes the hub re-check every contestant connection's token:
// a revoked one signs that device out, and a merged one now belongs to
// another player.
const EventRevalidate = "revalidate"

// PlayerForToken returns the player a device token belongs to.
func (g *Game) PlayerForToken(token string) (id string, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := findPlayerByToken(g.s, token); p != nil {
		return p.ID, true
	}
	return "", false
}

// Join adds a new player and returns the device's token.
func (g *Game) Join(name string) (playerID, token string, err error) {
	name = CleanName(name)
	err = g.change(func(s *State) ([]Event, error) {
		if name == "" {
			return nil, userErr("Enter a name.")
		}
		if p := findPlayerByName(s, name); p != nil {
			return nil, &NameTakenError{Name: p.Name}
		}
		token = NewToken()
		p := &Player{ID: NewID(), Name: name, TokenHash: []string{hashToken(token)}, JoinedAt: g.clock.Now()}
		s.Players = append(s.Players, p)
		playerID = p.ID
		g.logf(s, "", "%s joined", name)
		return nil, nil
	})
	return playerID, token, err
}

// Claim takes over an existing player's name from a new device. The player's
// other devices are signed out.
func (g *Game) Claim(name string) (playerID, token string, err error) {
	err = g.change(func(s *State) ([]Event, error) {
		p := findPlayerByName(s, name)
		if p == nil {
			return nil, userErr("Nobody is called %s.", CleanName(name))
		}
		token = NewToken()
		p.TokenHash = []string{hashToken(token)}
		p.ClaimCount++
		playerID = p.ID
		g.logf(s, "", "%s was claimed by a new device", p.Name)
		return []Event{{Type: EventRevalidate}}, nil
	})
	return playerID, token, err
}

func (g *Game) teamChangeAllowed(s *State, p *Player) error {
	if s.Active != nil {
		return userErr("Teams can't change during a clue.")
	}
	if s.Settings.TeamChangesLocked && p.TeamID != "" {
		return userErr("The presenters have locked the teams.")
	}
	return nil
}

func uniqueTeamName(s *State, name, except string) error {
	if name == "" {
		return userErr("Enter a team name.")
	}
	for _, t := range s.Teams {
		if t.ID != except && nameKey(t.Name) == nameKey(name) {
			return userErr("There's already a team called %s.", t.Name)
		}
	}
	return nil
}

// CreateTeam makes a team and puts the player on it.
func (g *Game) CreateTeam(playerID, name string) error {
	name = CleanName(name)
	return g.change(func(s *State) ([]Event, error) {
		p := findPlayer(s, playerID)
		if p == nil {
			return nil, userErr("Join the game first.")
		}
		if err := g.teamChangeAllowed(s, p); err != nil {
			return nil, err
		}
		if s.Settings.TeamChangesLocked {
			return nil, userErr("The presenters have locked the teams. Join one of them.")
		}
		if len(s.Teams) >= s.Settings.MaxTeams {
			return nil, userErr("All %d teams exist. Join one of them.", s.Settings.MaxTeams)
		}
		if err := uniqueTeamName(s, name, ""); err != nil {
			return nil, err
		}
		t := &Team{ID: NewID(), Name: name, CreatedAt: g.clock.Now()}
		s.Teams = append(s.Teams, t)
		p.TeamID = t.ID
		g.logf(s, "", "%s created team %s", p.Name, t.Name)
		return nil, nil
	})
}

// JoinTeam moves the player to a team.
func (g *Game) JoinTeam(playerID, teamID string) error {
	return g.change(func(s *State) ([]Event, error) {
		p := findPlayer(s, playerID)
		if p == nil {
			return nil, userErr("Join the game first.")
		}
		t := findTeam(s, teamID)
		if t == nil {
			return nil, userErr("That team no longer exists.")
		}
		if p.TeamID == teamID {
			return nil, nil
		}
		if err := g.teamChangeAllowed(s, p); err != nil {
			return nil, err
		}
		p.TeamID = teamID
		g.logf(s, "", "%s joined team %s", p.Name, t.Name)
		return nil, nil
	})
}

// LeaveTeam takes the player off their team.
func (g *Game) LeaveTeam(playerID string) error {
	return g.change(func(s *State) ([]Event, error) {
		p := findPlayer(s, playerID)
		if p == nil || p.TeamID == "" {
			return nil, nil
		}
		if err := g.teamChangeAllowed(s, p); err != nil {
			return nil, err
		}
		g.logf(s, "", "%s left team %s", p.Name, teamName(s, p.TeamID))
		p.TeamID = ""
		return nil, nil
	})
}

// --- presenter fixes ----------------------------------------------------------

// AddTeam is the presenter creating a team; it ignores the team limit.
func (g *Game) AddTeam(by, name string) (string, error) {
	name = CleanName(name)
	var id string
	err := g.change(func(s *State) ([]Event, error) {
		if err := uniqueTeamName(s, name, ""); err != nil {
			return nil, err
		}
		t := &Team{ID: NewID(), Name: name, CreatedAt: g.clock.Now()}
		s.Teams = append(s.Teams, t)
		id = t.ID
		g.logf(s, by, "created team %s", name)
		return nil, nil
	})
	return id, err
}

// RenameTeam renames a team.
func (g *Game) RenameTeam(by, teamID, name string) error {
	name = CleanName(name)
	return g.change(func(s *State) ([]Event, error) {
		t := findTeam(s, teamID)
		if t == nil {
			return nil, userErr("No such team.")
		}
		if err := uniqueTeamName(s, name, teamID); err != nil {
			return nil, err
		}
		g.logf(s, by, "renamed team %s to %s", t.Name, name)
		t.Name = name
		return nil, nil
	})
}

// replaceTeamRefs points everything about team from at team into, or drops it
// when into is empty.
func replaceTeamRefs(s *State, from, into string) {
	if s.ControlTeam == from {
		s.ControlTeam = into
	}
	if a := s.Active; a != nil {
		replaceActiveTeam(a, from, into)
	}
	if f := s.Final; f != nil {
		if ft, ok := f.Teams[from]; ok {
			delete(f.Teams, from)
			if _, has := f.Teams[into]; into != "" && !has {
				f.Teams[into] = ft
			}
		}
		if f.Showing == from {
			f.Showing = into
		}
	}
}

// swapTeam replaces from with into in a list of teams, keeping each once.
func swapTeam(xs []string, from, into string) []string {
	var out []string
	for _, x := range xs {
		if x == from {
			x = into
		}
		if x != "" && !contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func replaceActiveTeam(a *ActiveClue, from, into string) {
	if a.Answering == from {
		a.Answering = into
	}
	a.Queue = swapTeam(a.Queue, from, into)
	if a.Answering != "" {
		a.Queue = remove(a.Queue, a.Answering)
	}
	a.LockedOut = swapTeam(a.LockedOut, from, into)
	for i := range a.Buzzes {
		if a.Buzzes[i].TeamID == from {
			a.Buzzes[i].TeamID = into
		}
	}
	if a.DD != nil && a.DD.TeamID == from {
		a.DD.TeamID = into
	}
}

// dropTeam removes a team from the list of teams.
func dropTeam(s *State, id string) {
	var teams []*Team
	for _, x := range s.Teams {
		if x.ID != id {
			teams = append(teams, x)
		}
	}
	s.Teams = teams
}

// DeleteTeam removes a team and its score; its players have no team.
func (g *Game) DeleteTeam(by, teamID string) error {
	return g.change(func(s *State) ([]Event, error) {
		t := findTeam(s, teamID)
		if t == nil {
			return nil, userErr("No such team.")
		}
		for _, p := range s.Players {
			if p.TeamID == teamID {
				p.TeamID = ""
			}
		}
		var ledger []ScoreEntry
		for _, e := range s.Ledger {
			if e.TeamID != teamID {
				ledger = append(ledger, e)
			}
		}
		s.Ledger = ledger
		replaceTeamRefs(s, teamID, "")
		dropTeam(s, teamID)
		g.logf(s, by, "deleted team %s", t.Name)
		return nil, nil
	})
}

// MergeTeams moves every player of team from onto team into and deletes from.
// With keepScore, from's score entries move too; otherwise they are dropped.
func (g *Game) MergeTeams(by, from, into string, keepScore bool) error {
	return g.change(func(s *State) ([]Event, error) {
		f, t := findTeam(s, from), findTeam(s, into)
		if f == nil || t == nil || from == into {
			return nil, userErr("Pick two different teams.")
		}
		for _, p := range s.Players {
			if p.TeamID == from {
				p.TeamID = into
			}
		}
		moveEntries(s, from, into, keepScore)
		replaceTeamRefs(s, from, into)
		dropTeam(s, from)
		g.logf(s, by, "merged team %s into %s", f.Name, t.Name)
		return nil, nil
	})
}

// moveEntries gives team from's score entries to into, or drops them.
func moveEntries(s *State, from, into string, keep bool) {
	var ledger []ScoreEntry
	for _, e := range s.Ledger {
		if e.TeamID == from {
			if !keep {
				continue
			}
			e.TeamID = into
		}
		ledger = append(ledger, e)
	}
	s.Ledger = ledger
}

// MovePlayer puts a player on a team, or on none with an empty teamID.
func (g *Game) MovePlayer(by, playerID, teamID string) error {
	return g.change(func(s *State) ([]Event, error) {
		p := findPlayer(s, playerID)
		if p == nil {
			return nil, userErr("No such player.")
		}
		if teamID != "" && findTeam(s, teamID) == nil {
			return nil, userErr("No such team.")
		}
		p.TeamID = teamID
		g.logf(s, by, "moved %s to %s", p.Name, teamNameOrNone(s, teamID))
		return nil, nil
	})
}

func teamNameOrNone(s *State, id string) string {
	if id == "" {
		return "no team"
	}
	return teamName(s, id)
}

// RenamePlayer renames a player.
func (g *Game) RenamePlayer(by, playerID, name string) error {
	name = CleanName(name)
	return g.change(func(s *State) ([]Event, error) {
		p := findPlayer(s, playerID)
		if p == nil {
			return nil, userErr("No such player.")
		}
		if name == "" {
			return nil, userErr("Enter a name.")
		}
		if o := findPlayerByName(s, name); o != nil && o.ID != playerID {
			return nil, userErr("%s is taken; merge the players instead.", o.Name)
		}
		g.logf(s, by, "renamed player %s to %s", p.Name, name)
		p.Name = name
		return nil, nil
	})
}

// RemovePlayer deletes a player and signs out their devices.
func (g *Game) RemovePlayer(by, playerID string) error {
	return g.change(func(s *State) ([]Event, error) {
		p := findPlayer(s, playerID)
		if p == nil {
			return nil, userErr("No such player.")
		}
		var ps []*Player
		for _, x := range s.Players {
			if x.ID != playerID {
				ps = append(ps, x)
			}
		}
		s.Players = ps
		g.logf(s, by, "removed player %s", p.Name)
		return []Event{{Type: EventRevalidate}}, nil
	})
}

// SignOutPlayer revokes all of a player's device tokens but keeps the player,
// so they can claim the name again.
func (g *Game) SignOutPlayer(by, playerID string) error {
	return g.change(func(s *State) ([]Event, error) {
		p := findPlayer(s, playerID)
		if p == nil {
			return nil, userErr("No such player.")
		}
		p.TokenHash = nil
		g.logf(s, by, "signed out %s's devices", p.Name)
		return []Event{{Type: EventRevalidate}}, nil
	})
}

// MergePlayers makes player from's devices belong to player into, for one
// person who joined twice under different names. into keeps its name and, if
// it has one, its team.
func (g *Game) MergePlayers(by, from, into string) error {
	return g.change(func(s *State) ([]Event, error) {
		f, t := findPlayer(s, from), findPlayer(s, into)
		if f == nil || t == nil || from == into {
			return nil, userErr("Pick two different players.")
		}
		t.TokenHash = append(t.TokenHash, f.TokenHash...)
		if t.TeamID == "" {
			t.TeamID = f.TeamID
		}
		var ps []*Player
		for _, x := range s.Players {
			if x.ID != from {
				ps = append(ps, x)
			}
		}
		s.Players = ps
		if a := s.Active; a != nil {
			if until, ok := a.Penalties[from]; ok {
				delete(a.Penalties, from)
				if until.After(a.Penalties[into]) {
					a.Penalties[into] = until
				}
			}
		}
		g.logf(s, by, "merged player %s into %s", f.Name, t.Name)
		return []Event{{Type: EventRevalidate}}, nil
	})
}

// SetSettings replaces the settings, clamped to sane values.
func (g *Game) SetSettings(by string, st Settings) error {
	clamp := func(v, lo, hi int) int { return max(lo, min(hi, v)) }
	st.MaxTeams = clamp(st.MaxTeams, 1, 24)
	st.BuzzWindowMs = clamp(st.BuzzWindowMs, 0, 120000)
	st.SettleMs = clamp(st.SettleMs, 0, 2000)
	st.EarlyPenaltyMs = clamp(st.EarlyPenaltyMs, 0, 5000)
	st.CompensationSlackMs = clamp(st.CompensationSlackMs, 0, 1000)
	st.FinalSeconds = clamp(st.FinalSeconds, 0, 600)
	return g.change(func(s *State) ([]Event, error) {
		s.Settings = st
		g.logf(s, by, "changed the settings")
		return nil, nil
	})
}

// SetTitle sets the game's title on the TV.
func (g *Game) SetTitle(by, title string) error {
	return g.change(func(s *State) ([]Event, error) {
		s.Title = title
		return nil, nil
	})
}

// --- scores -----------------------------------------------------------------

// AdjustScore adds a manual ledger entry.
func (g *Game) AdjustScore(by, teamID string, delta int, reason string) error {
	return g.change(func(s *State) ([]Event, error) {
		if findTeam(s, teamID) == nil {
			return nil, userErr("No such team.")
		}
		if delta == 0 {
			return nil, userErr("Enter a non-zero amount.")
		}
		if reason == "" {
			reason = "Adjustment"
		}
		s.Ledger = append(s.Ledger, ScoreEntry{ID: NewID(), TeamID: teamID, Delta: delta, Reason: reason, At: g.clock.Now(), By: by})
		g.logf(s, by, "adjusted %s by %+d (%s)", teamName(s, teamID), delta, reason)
		return nil, nil
	})
}

// DeleteEntry removes one ledger entry. A judgment it came from stays in the
// clue's history, so prefer Undo for the active clue.
func (g *Game) DeleteEntry(by, entryID string) error {
	return g.change(func(s *State) ([]Event, error) {
		for i, e := range s.Ledger {
			if e.ID == entryID {
				s.Ledger = append(s.Ledger[:i:i], s.Ledger[i+1:]...)
				g.logf(s, by, "removed %+d from %s (%s)", e.Delta, teamName(s, e.TeamID), e.Reason)
				return nil, nil
			}
		}
		return nil, userErr("That score entry is already gone.")
	})
}

// SetControl sets the team that picks the next clue.
func (g *Game) SetControl(by, teamID string) error {
	return g.change(func(s *State) ([]Event, error) {
		if teamID != "" && findTeam(s, teamID) == nil {
			return nil, userErr("No such team.")
		}
		s.ControlTeam = teamID
		return nil, nil
	})
}
