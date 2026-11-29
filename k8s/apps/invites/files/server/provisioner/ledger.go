package provisioner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// User is an entry in users.json. bootstrap.sh acts on any other field it
// finds, such as password_file, so never add one that comes from a request.
type User struct {
	ID          string   `json:"id"`
	Email       string   `json:"email"`
	DisplayName string   `json:"displayName"`
	Groups      []string `json:"groups"`
}

// Status is how far a redemption has got.
type Status string

const (
	// Pending means the user is saved but may not be in LLDAP yet.
	Pending Status = "pending"
	// Complete means the user is in LLDAP, with all of their groups.
	Complete Status = "complete"
)

// Redemption records that a token was used. It stays after the user is
// removed, so that neither the token nor the username can be used again.
type Redemption struct {
	TokenHash string    `json:"tokenHash"`
	InviteID  string    `json:"inviteId"`
	Username  string    `json:"username"`
	Signer    string    `json:"signer"`
	Time      time.Time `json:"time"`
	Status    Status    `json:"status"`
	// UserUUID identifies the account in LLDAP, once it's known to be this
	// redemption's. It stays the same if the account is edited, but not if it's
	// deleted and created again.
	UserUUID string `json:"userUuid,omitempty"`
}

// Revocation stops an invite from being used until it expires.
type Revocation struct {
	InviteID  string    `json:"inviteId"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// Ledger records which invites have been used or revoked.
type Ledger struct {
	Redemptions []Redemption `json:"redemptions"`
	Revocations []Revocation `json:"revocations"`
}

// State is everything the provisioner stores.
type State struct {
	// Users are kept exactly as written: admins can edit them by hand.
	Users  []json.RawMessage
	Ledger Ledger
	// Version detects changes made since the state was loaded.
	Version string
}

// ParseState decodes the stored files. A missing ledger is an error, not an
// empty ledger, which would let used tokens work again.
func ParseState(users, ledger, version string) (*State, error) {
	s := &State{Version: version}
	dec := json.NewDecoder(strings.NewReader(users))
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decoding users: %w", err)
		}
		if _, err := decodeUser(raw); err != nil {
			return nil, err
		}
		s.Users = append(s.Users, raw)
	}
	if strings.TrimSpace(ledger) == "" {
		return nil, errors.New("ledger is missing or empty")
	}
	if err := json.Unmarshal([]byte(ledger), &s.Ledger); err != nil {
		return nil, fmt.Errorf("decoding ledger: %w", err)
	}
	return s, nil
}

// Encode returns the files to store. Users are in bootstrap.sh's format: JSON
// objects one after another, not in an array.
func (s *State) Encode() (users, ledger string, err error) {
	var out bytes.Buffer
	for _, raw := range s.Users {
		if err := json.Indent(&out, raw, "", "  "); err != nil {
			return "", "", fmt.Errorf("encoding users: %w", err)
		}
		out.WriteByte('\n')
	}
	encoded, err := json.MarshalIndent(s.Ledger, "", "  ")
	if err != nil {
		return "", "", fmt.Errorf("encoding ledger: %w", err)
	}
	return out.String(), string(encoded) + "\n", nil
}

// FindUser returns the user with this ID, or nil.
func (s *State) FindUser(id string) (*User, error) {
	for _, raw := range s.Users {
		user, err := decodeUser(raw)
		if err != nil {
			return nil, err
		}
		if strings.EqualFold(user.ID, id) {
			return &user, nil
		}
	}
	return nil, nil
}

// AddUser saves a new user.
func (s *State) AddUser(user User) error {
	raw, err := json.Marshal(user)
	if err != nil {
		return fmt.Errorf("encoding user: %w", err)
	}
	s.Users = append(s.Users, raw)
	return nil
}

// Redemption returns the redemption of a token, or nil.
func (s *State) Redemption(tokenHash string) *Redemption {
	return s.redemption(func(r Redemption) bool { return r.TokenHash == tokenHash })
}

// UsernameUsed reports whether an invite has ever created this username.
func (s *State) UsernameUsed(username string) bool {
	return s.redemption(func(r Redemption) bool { return strings.EqualFold(r.Username, username) }) != nil
}

func (s *State) redemption(match func(Redemption) bool) *Redemption {
	if i := slices.IndexFunc(s.Ledger.Redemptions, match); i >= 0 {
		return &s.Ledger.Redemptions[i]
	}
	return nil
}

// Undo removes a pending redemption and its user, unless it's known to have
// created an account: bootstrap would delete that account, and the token would
// work again.
func (s *State) Undo(tokenHash string) {
	r := s.Redemption(tokenHash)
	if r == nil || r.Status != Pending || r.UserUUID != "" {
		return
	}
	username := r.Username
	s.Users = slices.DeleteFunc(s.Users, func(raw json.RawMessage) bool {
		user, err := decodeUser(raw)
		return err == nil && user.ID == username
	})
	s.Ledger.Redemptions = slices.DeleteFunc(s.Ledger.Redemptions, func(r Redemption) bool {
		return r.TokenHash == tokenHash
	})
}

// IsRevoked reports whether an invite has been revoked.
func (s *State) IsRevoked(inviteID string) bool {
	return slices.ContainsFunc(s.Ledger.Revocations, func(r Revocation) bool { return r.InviteID == inviteID })
}

// Revoke records a revocation, and drops those for expired invites.
func (s *State) Revoke(inviteID string, expires, now time.Time) {
	s.Ledger.Revocations = slices.DeleteFunc(s.Ledger.Revocations, func(r Revocation) bool {
		return !r.ExpiresAt.After(now)
	})
	if !s.IsRevoked(inviteID) {
		s.Ledger.Revocations = append(s.Ledger.Revocations, Revocation{InviteID: inviteID, ExpiresAt: expires.UTC()})
	}
}

func decodeUser(raw json.RawMessage) (User, error) {
	var user User
	if err := json.Unmarshal(raw, &user); err != nil {
		return User{}, fmt.Errorf("decoding user: %w", err)
	}
	if user.ID == "" {
		return User{}, errors.New("a user in users.json has no id")
	}
	return user, nil
}
