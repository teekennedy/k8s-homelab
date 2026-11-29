package web

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	// The __Host- prefix keeps other *.msng.to sites from setting these.
	sessionCookie = "__Host-session"
	loginCookie   = "__Host-login"

	sessionLifetime = time.Hour
	loginLifetime   = 10 * time.Minute
	maxEntries      = 1000
	oidcTimeout     = 10 * time.Second
)

var errNotAdmin = errors.New("not in an admin group")

// AuthConfig configures admin sign-in.
type AuthConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	// AdminGroups are the groups whose members can manage invites.
	AdminGroups []string
}

type session struct {
	username string
}

type login struct {
	state, nonce, verifier string
}

// auth signs admins in with OIDC. Restarting the server signs everyone out.
type auth struct {
	config   AuthConfig
	client   *http.Client
	sessions *expiring[session]
	logins   *expiring[login]

	mu       sync.Mutex
	provider *oidc.Provider
}

func newAuth(config AuthConfig, now func() time.Time) *auth {
	return &auth{
		config:   config,
		client:   &http.Client{Timeout: oidcTimeout},
		sessions: newExpiring[session](sessionLifetime, now),
		logins:   newExpiring[login](loginLifetime, now),
	}
}

// session returns the admin making the request.
func (a *auth) session(r *http.Request) (session, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return session{}, false
	}
	return a.sessions.get(cookie.Value)
}

func (a *auth) start(w http.ResponseWriter, r *http.Request) error {
	config, _, err := a.oauth2(r.Context())
	if err != nil {
		return err
	}
	l := login{state: rand.Text(), nonce: rand.Text(), verifier: oauth2.GenerateVerifier()}
	setCookie(w, loginCookie, a.logins.add(l), loginLifetime)
	url := config.AuthCodeURL(l.state, oidc.Nonce(l.nonce), oauth2.S256ChallengeOption(l.verifier))
	http.Redirect(w, r, url, http.StatusFound)
	return nil
}

// finish completes a sign-in and starts a session.
func (a *auth) finish(w http.ResponseWriter, r *http.Request) error {
	cookie, err := r.Cookie(loginCookie)
	if err != nil {
		return fmt.Errorf("reading login cookie: %w", err)
	}
	// Each sign-in gets one attempt.
	l, ok := a.logins.take(cookie.Value)
	setCookie(w, loginCookie, "", -1)
	if !ok || r.FormValue("state") != l.state {
		return errors.New("the sign-in expired, or its state doesn't match")
	}
	if code := r.FormValue("error"); code != "" {
		return fmt.Errorf("identity provider refused the sign-in: %q", code)
	}
	username, err := a.identify(r.Context(), r.FormValue("code"), l)
	if err != nil {
		return err
	}
	if old, err := r.Cookie(sessionCookie); err == nil {
		a.sessions.take(old.Value)
	}
	setCookie(w, sessionCookie, a.sessions.add(session{username: username}), sessionLifetime)
	slog.InfoContext(r.Context(), "admin signed in", "user", username)
	return nil
}

func (a *auth) signOut(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		a.sessions.take(cookie.Value)
	}
	setCookie(w, sessionCookie, "", -1)
}

// identify exchanges the code, and returns the username if they're an admin.
func (a *auth) identify(ctx context.Context, code string, l login) (string, error) {
	config, provider, err := a.oauth2(ctx)
	if err != nil {
		return "", err
	}
	ctx = oidc.ClientContext(ctx, a.client)
	token, err := config.Exchange(ctx, code, oauth2.VerifierOption(l.verifier))
	if err != nil {
		return "", fmt.Errorf("exchanging code: %w", err)
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return "", errors.New("no ID token in the response")
	}
	idToken, err := provider.Verifier(&oidc.Config{ClientID: a.config.ClientID}).Verify(ctx, raw)
	if err != nil {
		return "", fmt.Errorf("verifying ID token: %w", err)
	}
	if idToken.Nonce != l.nonce {
		return "", errors.New("the ID token's nonce doesn't match")
	}
	return a.admin(ctx, provider, token, idToken.Subject)
}

// admin returns the user's name if they're an admin. It asks for user info
// because Authelia leaves groups out of the ID token.
func (a *auth) admin(
	ctx context.Context, provider *oidc.Provider, token *oauth2.Token, subject string,
) (string, error) {
	info, err := provider.UserInfo(ctx, oauth2.StaticTokenSource(token))
	if err != nil {
		return "", fmt.Errorf("getting user info: %w", err)
	}
	if info.Subject != subject {
		return "", errors.New("user info is for a different user")
	}
	var claims struct {
		Username string   `json:"preferred_username"`
		Groups   []string `json:"groups"`
	}
	if err := info.Claims(&claims); err != nil {
		return "", fmt.Errorf("decoding user info: %w", err)
	}
	isAdmin := func(group string) bool { return slices.Contains(a.config.AdminGroups, group) }
	if claims.Username == "" || !slices.ContainsFunc(claims.Groups, isAdmin) {
		return "", errNotAdmin
	}
	return claims.Username, nil
}

// oauth2 finds the provider on first use, so that the invite pages still work
// while it's down.
func (a *auth) oauth2(ctx context.Context) (*oauth2.Config, *oidc.Provider, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.provider == nil {
		// The provider keeps this context to fetch keys later. The client's
		// timeout matters here, since every other sign-in waits for a.mu.
		provider, err := oidc.NewProvider(oidc.ClientContext(context.WithoutCancel(ctx), a.client), a.config.Issuer)
		if err != nil {
			return nil, nil, fmt.Errorf("finding the identity provider: %w", err)
		}
		a.provider = provider
	}
	endpoint := a.provider.Endpoint()
	endpoint.AuthStyle = oauth2.AuthStyleInHeader // client_secret_basic
	return &oauth2.Config{
		ClientID:     a.config.ClientID,
		ClientSecret: a.config.ClientSecret,
		Endpoint:     endpoint,
		RedirectURL:  a.config.RedirectURL,
		Scopes:       []string{oidc.ScopeOpenID, "profile", "groups"},
	}, a.provider, nil
}

func setCookie(w http.ResponseWriter, name, value string, lifetime time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: int(lifetime.Seconds()),
		// Lax, since the identity provider redirects back here.
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

// expiring holds values under random IDs until they expire.
type expiring[T any] struct {
	lifetime time.Duration
	now      func() time.Time

	mu      sync.Mutex
	entries map[string]entry[T]
}

type entry[T any] struct {
	value   T
	expires time.Time
}

func newExpiring[T any](lifetime time.Duration, now func() time.Time) *expiring[T] {
	return &expiring[T]{lifetime: lifetime, now: now, entries: map[string]entry[T]{}}
}

// add returns the value's new ID. If there's no room, it drops the oldest
// value: anyone can start a sign-in, so refusing would let them lock out admins.
func (e *expiring[T]) add(value T) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	var oldest string
	for id, old := range e.entries {
		if !now.Before(old.expires) {
			delete(e.entries, id)
		} else if oldest == "" || old.expires.Before(e.entries[oldest].expires) {
			oldest = id
		}
	}
	if len(e.entries) >= maxEntries {
		delete(e.entries, oldest)
	}
	id := rand.Text()
	e.entries[id] = entry[T]{value: value, expires: now.Add(e.lifetime)}
	return id
}

func (e *expiring[T]) get(id string) (value T, ok bool) { //nolint:ireturn // T is never an interface.
	e.mu.Lock()
	defer e.mu.Unlock()
	found, ok := e.entries[id]
	if !ok || !e.now().Before(found.expires) {
		return value, false
	}
	return found.value, true
}

// take returns a value and removes it.
func (e *expiring[T]) take(id string) (value T, ok bool) { //nolint:ireturn // T is never an interface.
	value, ok = e.get(id)
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, still := e.entries[id]; !still {
		var zero T
		return zero, false
	}
	delete(e.entries, id)
	return value, ok
}
