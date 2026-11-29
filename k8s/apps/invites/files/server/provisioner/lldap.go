package provisioner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxLLDAPResponse = 8 << 20

// errUnauthorized means LLDAP rejected our token.
var errUnauthorized = errors.New("LLDAP rejected the access token")

// RejectedError means LLDAP processed a request and refused it. After any
// other error, the request may or may not have taken effect.
type RejectedError struct{ Message string }

func (e *RejectedError) Error() string { return "LLDAP: " + e.Message }

// DirectoryUser is a user in LLDAP.
type DirectoryUser struct {
	ID          string
	UUID        string
	Email       string
	DisplayName string
	Groups      []string
}

// LLDAP is a client for the few GraphQL operations the provisioner needs.
type LLDAP struct {
	url      string
	username string
	password string
	client   *http.Client

	mu    sync.Mutex
	token string
}

// NewLLDAP returns a client that signs in as an LLDAP admin.
func NewLLDAP(url, username, password string) *LLDAP {
	return &LLDAP{
		url:      strings.TrimSuffix(url, "/"),
		username: username,
		password: password,
		client:   &http.Client{Timeout: 10 * time.Second},
	}
}

// Groups returns every group's ID by name.
func (l *LLDAP) Groups(ctx context.Context) (map[string]int, error) {
	var data struct {
		Groups []struct {
			ID          int    `json:"id"`
			DisplayName string `json:"displayName"`
		} `json:"groups"`
	}
	if err := l.query(ctx, `query {groups {id displayName}}`, nil, &data); err != nil {
		return nil, err
	}
	groups := make(map[string]int, len(data.Groups))
	for _, g := range data.Groups {
		groups[g.DisplayName] = g.ID
	}
	return groups, nil
}

// Users returns every user.
func (l *LLDAP) Users(ctx context.Context) ([]DirectoryUser, error) {
	var data struct {
		Users []struct {
			ID          string `json:"id"`
			UUID        string `json:"uuid"`
			Email       string `json:"email"`
			DisplayName string `json:"displayName"`
			Groups      []struct {
				DisplayName string `json:"displayName"`
			} `json:"groups"`
		} `json:"users"`
	}
	query := `query {users {id uuid email displayName groups {displayName}}}`
	if err := l.query(ctx, query, nil, &data); err != nil {
		return nil, err
	}
	users := make([]DirectoryUser, 0, len(data.Users))
	for _, u := range data.Users {
		user := DirectoryUser{ID: u.ID, UUID: u.UUID, Email: u.Email, DisplayName: u.DisplayName}
		for _, g := range u.Groups {
			user.Groups = append(user.Groups, g.DisplayName)
		}
		users = append(users, user)
	}
	return users, nil
}

// CreateUser creates a user without a password, so they can't sign in until
// they set one.
func (l *LLDAP) CreateUser(ctx context.Context, user User) error {
	return l.query(ctx, `mutation ($user: CreateUserInput!) {createUser(user: $user) {id}}`, map[string]any{
		"user": map[string]string{"id": user.ID, "email": user.Email, "displayName": user.DisplayName},
	}, nil)
}

// AddToGroup adds a user to a group.
func (l *LLDAP) AddToGroup(ctx context.Context, userID string, groupID int) error {
	query := `mutation ($user: String!, $group: Int!) {addUserToGroup(userId: $user, groupId: $group) {ok}}`
	return l.query(ctx, query, map[string]any{"user": userID, "group": groupID}, nil)
}

// query runs a GraphQL operation, signing in again if the token has expired.
func (l *LLDAP) query(ctx context.Context, query string, variables map[string]any, data any) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.token != "" {
		err := l.graphQL(ctx, query, variables, data)
		if !errors.Is(err, errUnauthorized) {
			return err
		}
	}
	if err := l.login(ctx); err != nil {
		return err
	}
	return l.graphQL(ctx, query, variables, data)
}

func (l *LLDAP) login(ctx context.Context) error {
	var out struct {
		Token string `json:"token"`
	}
	l.token = ""
	body := map[string]string{"username": l.username, "password": l.password}
	if err := l.post(ctx, "/auth/simple/login", body, &out); err != nil {
		return fmt.Errorf("signing in to LLDAP: %w", err)
	}
	if out.Token == "" {
		return errors.New("signing in to LLDAP: no token in the response")
	}
	l.token = out.Token
	return nil
}

func (l *LLDAP) graphQL(ctx context.Context, query string, variables map[string]any, data any) error {
	var out struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	body := map[string]any{"query": query, "variables": variables}
	if err := l.post(ctx, "/api/graphql", body, &out); err != nil {
		return err
	}
	// GraphQL reports errors with HTTP 200.
	if len(out.Errors) > 0 {
		return &RejectedError{Message: out.Errors[0].Message}
	}
	if len(out.Data) == 0 || string(out.Data) == "null" {
		return errors.New("LLDAP returned no data")
	}
	if data == nil {
		return nil
	}
	if err := json.Unmarshal(out.Data, data); err != nil {
		return fmt.Errorf("decoding LLDAP data: %w", err)
	}
	return nil
}

func (l *LLDAP) post(ctx context.Context, path string, body, out any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encoding LLDAP request: %w", err)
	}
	//nolint:gosec // G704: the URL comes from the config file.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.url+path, bytes.NewReader(encoded))
	if err != nil {
		return fmt.Errorf("creating LLDAP request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if l.token != "" {
		req.Header.Set("Authorization", "Bearer "+l.token)
	}
	resp, err := l.client.Do(req) //nolint:gosec // G704: as above.
	if err != nil {
		return fmt.Errorf("calling LLDAP: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return errUnauthorized
	default:
		return fmt.Errorf("LLDAP returned %s", resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxLLDAPResponse)).Decode(out); err != nil {
		return fmt.Errorf("decoding LLDAP response: %w", err)
	}
	return nil
}
