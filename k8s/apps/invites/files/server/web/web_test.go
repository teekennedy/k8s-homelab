package web

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite/invitetest"
	"git.msng.to/teekennedy/k8s-homelab/invites/provisioner"
)

// directory is an in-memory LLDAP.
type directory struct {
	groups map[string]int
	users  []provisioner.DirectoryUser
	// groupErr makes AddToGroup fail, which leaves a redemption pending.
	groupErr error
}

func (d *directory) Groups(context.Context) (map[string]int, error) { return d.groups, nil }

func (d *directory) Users(context.Context) ([]provisioner.DirectoryUser, error) { return d.users, nil }

func (d *directory) CreateUser(_ context.Context, u provisioner.User) error {
	d.users = append(d.users, provisioner.DirectoryUser{ID: u.ID, UUID: u.ID, Email: u.Email, DisplayName: u.DisplayName})
	return nil
}

func (d *directory) AddToGroup(_ context.Context, id string, group int) error {
	if d.groupErr != nil {
		return d.groupErr
	}
	for i := range d.users {
		for name, groupID := range d.groups {
			if d.users[i].ID == id && groupID == group {
				d.users[i].Groups = append(d.users[i].Groups, name)
			}
		}
	}
	return nil
}

// cluster is an in-memory ConfigMap.
type cluster struct {
	mu            sync.Mutex
	users, ledger string
}

func (c *cluster) Load(context.Context) (*provisioner.State, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return provisioner.ParseState(c.users, c.ledger, "") //nolint:wrapcheck // A fake.
}

func (c *cluster) Save(_ context.Context, s *provisioner.State) (err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.users, c.ledger, err = s.Encode()
	return err //nolint:wrapcheck // A fake.
}

func (c *cluster) BootstrapActive(context.Context) (bool, error) { return false, nil }

// flaky is a real client for a real provisioner, with calls that can fail.
type flaky struct {
	Provisioner
	revokeErr, accountsErr error
	// beforeRevoke runs ahead of each revocation.
	beforeRevoke func()
}

func (f *flaky) Revoke(ctx context.Context, signed invite.Signed) (api.RevokeStatus, error) {
	if f.beforeRevoke != nil {
		f.beforeRevoke()
	}
	if f.revokeErr != nil {
		return "", f.revokeErr
	}
	return f.Provisioner.Revoke(ctx, signed) //nolint:wrapcheck // A fake.
}

func (f *flaky) Accounts(ctx context.Context, tokens []string) (map[string]api.Account, error) {
	if f.accountsErr != nil {
		return nil, f.accountsErr
	}
	return f.Provisioner.Accounts(ctx, tokens) //nolint:wrapcheck // A fake.
}

// idp is an OIDC provider. Tests change its fields to make it misbehave.
type idp struct {
	t          *testing.T
	server     *httptest.Server
	key        *rsa.PrivateKey
	groups     []string
	nonce      string // Replaces the requested nonce, if set.
	infoSub    string
	challenge  string
	savedNonce string
}

func newIDP(t *testing.T) *idp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &idp{t: t, key: key, groups: []string{"invite-admins"}, infoSub: "subject"}
	mux := http.NewServeMux()
	p.server = httptest.NewServer(mux)
	t.Cleanup(p.server.Close)
	base := p.server.URL
	reply := func(body any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { writeJSON(w, r, http.StatusOK, body) }
	}
	mux.HandleFunc("GET /.well-known/openid-configuration", reply(map[string]any{
		"issuer": base, "authorization_endpoint": base + "/auth", "token_endpoint": base + "/token",
		"jwks_uri": base + "/keys", "userinfo_endpoint": base + "/userinfo",
		"id_token_signing_alg_values_supported": []string{"RS256"},
	}))
	mux.HandleFunc("GET /keys", reply(map[string]any{"keys": []any{map[string]string{
		"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k",
		"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
	}}}))
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("GET /userinfo", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusOK, map[string]any{
			"sub": p.infoSub, "preferred_username": "tester", "groups": p.groups,
		})
	})
	return p
}

func (p *idp) token(w http.ResponseWriter, r *http.Request) {
	user, secret, _ := r.BasicAuth()
	sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
	if user != "invites" || secret != "secret" || b64(sum[:]) != p.challenge {
		p.t.Error("wrong client secret or PKCE verifier")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	nonce := p.savedNonce
	if p.nonce != "" {
		nonce = p.nonce
	}
	now := time.Now()
	writeJSON(w, r, http.StatusOK, map[string]any{
		"access_token": "access", "token_type": "Bearer", "id_token": p.sign(map[string]any{
			"iss": p.server.URL, "aud": "invites", "sub": "subject", "nonce": nonce,
			"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		}),
	})
}

func (p *idp) sign(claims map[string]any) string {
	body, err := json.Marshal(claims)
	if err != nil {
		p.t.Fatal(err)
	}
	unsigned := b64([]byte(`{"alg":"RS256","kid":"k"}`)) + "." + b64(body)
	sum := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, sum[:])
	if err != nil {
		p.t.Fatal(err)
	}
	return unsigned + "." + b64(signature)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

type fixture struct {
	t       *testing.T
	key     *invitetest.Key
	idp     *idp
	dir     *directory
	cluster *cluster
	service *provisioner.Service
	flaky   *flaky
	store   *Store
	server  *httptest.Server
	browser *http.Client
	now     time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, key: invitetest.NewKey(t, "main"), idp: newIDP(t), now: time.Now()}
	clock := func() time.Time { return f.now }
	f.dir = &directory{groups: map[string]int{"jellyfin-users": 1, "seerr-users": 2, "romm-users": 3}}

	signers := []invite.Signer{f.key.Signer("main")}
	verifier, err := invite.NewVerifier(invitetest.Origin, signers, clock)
	if err != nil {
		t.Fatal(err)
	}
	f.cluster = &cluster{ledger: "{}"}
	f.service, err = provisioner.New(provisioner.Options{
		Verifier: verifier, Signers: signers,
		Allowed: []invite.Group{
			{Name: "jellyfin-users"}, {Name: "seerr-users", Requires: []string{"jellyfin-users"}}, {Name: "romm-users"},
		},
		Reserved:  func() ([]string, error) { return []string{"release-bot"}, nil },
		Directory: f.dir, Cluster: f.cluster, Now: clock,
		BootstrapWait: time.Second, BootstrapPoll: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	internal := httptest.NewServer(f.service.Handler(5 * time.Second))
	t.Cleanup(internal.Close)
	f.flaky = &flaky{Provisioner: NewClient(internal.URL, 5*time.Second)}

	f.store, err = OpenStore(t.Context(), filepath.Join(t.TempDir(), "invites.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.store.Close() })
	f.serve(clock)
	return f
}

func (f *fixture) serve(clock func() time.Time) {
	f.t.Helper()
	app, err := New(Options{ //nolint:gosec // G101: a fake secret.
		Origin: invitetest.Origin, PasswordURL: "https://auth.example.com/reset", Store: f.store,
		Provisioner: f.flaky, Now: clock,
		Auth: AuthConfig{
			Issuer: f.idp.server.URL, ClientID: "invites", ClientSecret: "secret",
			AdminGroups: []string{"invite-admins", "full-admin"},
		},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	handler, err := app.Handler()
	if err != nil {
		f.t.Fatal(err)
	}
	// TLS, since the cookies are Secure.
	f.server = httptest.NewTLSServer(handler)
	f.t.Cleanup(f.server.Close)
	f.browser = f.server.Client()
	f.browser.Jar, err = cookiejar.New(nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
}

type response struct {
	status int
	header http.Header
	body   string
}

func (f *fixture) do(method, path, body string, headers ...string) response {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), method, f.server.URL+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	for pair := range slices.Chunk(headers, 2) {
		req.Header.Set(pair[0], pair[len(pair)-1])
	}
	resp, err := f.browser.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(resp.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return response{resp.StatusCode, resp.Header, string(content)}
}

// post sends JSON, decodes the response into out, and returns any error code.
func (f *fixture) post(path string, in, out any) (status int, code string) {
	f.t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		f.t.Fatal(err)
	}
	resp := f.do(http.MethodPost, path, string(body))
	var apiErr api.Error
	if resp.status != http.StatusOK {
		out = &apiErr
	}
	if out != nil {
		if err := json.Unmarshal([]byte(resp.body), out); err != nil {
			f.t.Fatalf("POST %s: %d %s", path, resp.status, resp.body)
		}
	}
	return resp.status, apiErr.Code
}

// startSignIn goes as far as the identity provider, and returns the state.
func (f *fixture) startSignIn() string {
	f.t.Helper()
	location, err := url.Parse(f.do(http.MethodGet, "/admin/login", "").header.Get("Location"))
	if err != nil {
		f.t.Fatal(err)
	}
	query := location.Query()
	if query.Get("code_challenge_method") != "S256" || query.Get("redirect_uri") != invitetest.Origin+"/admin/callback" {
		f.t.Errorf("wrong sign-in request: %s", location)
	}
	f.idp.challenge, f.idp.savedNonce = query.Get("code_challenge"), query.Get("nonce")
	return query.Get("state")
}

func (f *fixture) signIn() response {
	f.t.Helper()
	return f.do(http.MethodGet, "/admin/callback?code=c&state="+f.startSignIn(), "")
}

func (f *fixture) mustSignIn() {
	f.t.Helper()
	if resp := f.signIn(); resp.status != http.StatusFound || resp.header.Get("Location") != "/admin" {
		f.t.Fatalf("sign-in failed: %d %s", resp.status, resp.body)
	}
}

type draftResponse struct {
	ID          string   `json:"id"`
	Payload     []byte   `json:"payload"`
	Credentials []string `json:"credentials"`
}

func (f *fixture) draft(key string, groups ...string) (draft draftResponse, status int) {
	f.t.Helper()
	status, _ = f.post("/admin/api/drafts", map[string]any{
		"key": key, "label": "Alice", "groups": groups, "expiresAt": f.now.Add(time.Hour).Unix(),
	}, &draft)
	return draft, status
}

func (f *fixture) sign(d draftResponse) (status int, code string) {
	f.t.Helper()
	return f.post("/admin/api/drafts/"+d.ID+"/sign", map[string]any{
		"assertion": f.key.Sign(d.Payload).Assertion,
	}, nil)
}

// create makes an invite through the admin API.
func (f *fixture) create(groups ...string) Record {
	f.t.Helper()
	d, status := f.draft("", groups...)
	if status != http.StatusOK {
		f.t.Fatalf("draft: got %d", status)
	}
	if status, code := f.sign(d); status != http.StatusOK {
		f.t.Fatalf("sign: got %d %s", status, code)
	}
	return f.only()
}

func (f *fixture) only() Record {
	f.t.Helper()
	records, err := f.store.List(f.t.Context())
	if err != nil || len(records) != 1 {
		f.t.Fatalf("got %d invites, %v", len(records), err)
	}
	return records[0]
}

func (f *fixture) lookup(token string) string {
	f.t.Helper()
	_, code := f.post("/api/invite/lookup", map[string]string{"token": token}, nil)
	return code
}

func (f *fixture) accept(token, username string) (status int, code string) {
	f.t.Helper()
	return f.post("/api/invite/accept", map[string]any{
		"token": token, "profile": invite.Profile{Username: username, Email: username + "@example.com"},
	}, nil)
}

func TestInviteFlow(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	record := f.create("jellyfin-users", "seerr-users")
	if record.CreatedBy != "tester" {
		t.Errorf("created by %q", record.CreatedBy)
	}
	page := f.do(http.MethodGet, "/admin", "").body
	if !strings.Contains(page, invitetest.Origin+"/invite#"+record.Token) || !strings.Contains(page, "Ready") {
		t.Error("the list doesn't show the invite's link")
	}
	if code := f.lookup(record.Token); code != "" {
		t.Errorf("lookup: got %s", code)
	}
}

func TestAcceptCreatesUser(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	record := f.create("jellyfin-users", "seerr-users")
	var out struct {
		Profile         invite.Profile
		Jellyfin, Seerr bool
	}
	status, code := f.post("/api/invite/accept", map[string]any{
		"token":   record.Token,
		"profile": invite.Profile{Username: "alice", Email: "Alice@example.com", DisplayName: "O’Brien"},
	}, &out)
	want := invite.Profile{Username: "alice", Email: "alice@example.com", DisplayName: "O'Brien"}
	if status != http.StatusOK || out.Profile != want || !out.Jellyfin || !out.Seerr {
		t.Errorf("accept: got %d %s, %+v", status, code, out)
	}
	if len(f.dir.users) != 1 || len(f.dir.users[0].Groups) != 2 {
		t.Errorf("wrong users in LLDAP: %+v", f.dir.users)
	}
	if f.only().Username != "alice" {
		t.Error("the invite isn't marked as used")
	}
	if !strings.Contains(f.do(http.MethodGet, "/admin", "").body, "Used") {
		t.Error("the list doesn't show that the invite was used")
	}
}

// lookupUsed opens a link again after its account was created.
func (f *fixture) lookupUsed(token string) {
	f.t.Helper()
	var out struct {
		Profile         invite.Profile
		Jellyfin, Seerr bool
	}
	status, code := f.post("/api/invite/lookup", map[string]string{"token": token}, &out)
	// Links can be forwarded, so this mustn't reveal the email address.
	if status != http.StatusOK || out.Profile != (invite.Profile{Username: "alice"}) || !out.Jellyfin || out.Seerr {
		f.t.Errorf("used link: got %d %s, %+v", status, code, out)
	}
}

func TestUsedLinkShowsPasswordSteps(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	record := f.create("jellyfin-users")
	if status, code := f.accept(record.Token, "alice"); status != http.StatusOK {
		t.Fatalf("accept: got %d %s", status, code)
	}
	f.lookupUsed(record.Token)

	f.flaky.accountsErr = errors.New("unavailable")
	if code := f.lookup(record.Token); code != api.CodeUnavailable {
		t.Errorf("provisioner unavailable: got %q", code)
	}
	f.flaky.accountsErr = nil
	f.cluster.users = "" // An admin removes the account.
	if code := f.lookup(record.Token); code != codeLinkUnusable {
		t.Errorf("removed account: got %q", code)
	}
}

// TestBackgroundCompletion finishes an account after its request has failed.
func TestBackgroundCompletion(t *testing.T) {
	for name, open := range map[string]func(f *fixture, record Record){
		"link": func(f *fixture, record Record) { f.lookupUsed(record.Token) },
		"list": func(f *fixture, _ Record) {
			if body := f.do(http.MethodGet, "/admin", "").body; !strings.Contains(body, "by alice") {
				f.t.Error("the list doesn't show who used the invite")
			}
		},
		"edit page": func(f *fixture, record Record) {
			body := f.do(http.MethodGet, "/admin/invites/"+record.Key, "").body
			if !strings.Contains(body, "alice has already used this invite") {
				f.t.Error("the used invite can be edited")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.mustSignIn()
			record := f.create("jellyfin-users")
			f.dir.groupErr = errors.New("unavailable")
			if status, _ := f.accept(record.Token, "alice"); status != http.StatusServiceUnavailable {
				t.Fatalf("accept: got %d", status)
			}
			if code := f.lookup(record.Token); code != "" || f.only().Username != "" {
				t.Errorf("pending: got %q, used by %q", code, f.only().Username)
			}
			f.dir.groupErr = nil
			if err := f.service.Reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			open(f, record)
			if got := f.only().Username; got != "alice" {
				t.Errorf("saved username %q", got)
			}
		})
	}
}

func TestListWorksWithoutProvisioner(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	f.create("jellyfin-users")
	f.flaky.accountsErr = errors.New("unavailable")
	if resp := f.do(http.MethodGet, "/admin", ""); resp.status != http.StatusOK || !strings.Contains(resp.body, "Ready") {
		t.Errorf("got %d", resp.status)
	}
}

func TestInvalidDetailsCanBeFixed(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	record := f.create("jellyfin-users")
	if _, code := f.accept(record.Token, "release-bot"); code != api.CodeInvalidField {
		t.Errorf("reserved username: got %s", code)
	}
	if status, code := f.accept(record.Token, "alice"); status != http.StatusOK {
		t.Errorf("after fixing it: got %d %s", status, code)
	}
}

func TestUnusableLinksLookTheSame(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	expired := f.create("jellyfin-users")
	f.now = f.now.Add(2 * time.Hour)
	for name, token := range map[string]string{
		"expired": expired.Token, "unknown": invite.NewToken(), "malformed": "x", "empty": "",
	} {
		if code := f.lookup(token); code != codeLinkUnusable {
			t.Errorf("%s: lookup got %q", name, code)
		}
		if _, code := f.accept(token, "alice"); code != codeLinkUnusable {
			t.Errorf("%s: accept got %q", name, code)
		}
	}
}

func TestEditReplacesOldVersion(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	old := f.create("jellyfin-users", "romm-users")
	d, _ := f.draft(old.Key, "jellyfin-users")
	if status, code := f.sign(d); status != http.StatusOK {
		t.Fatalf("got %d %s", status, code)
	}
	edited := f.only()
	if edited.Token != old.Token || edited.Payload.ID == old.Payload.ID || len(edited.Payload.Groups) != 1 {
		t.Errorf("wrong edited invite: %+v", edited.Payload)
	}
	_, err := f.flaky.Redeem(t.Context(), api.RedeemRequest{
		Invite: old.Signed, Token: old.Token, Profile: invite.Profile{Username: "alice", Email: "a@example.com"},
	})
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || apiErr.Code != api.CodeRevoked {
		t.Errorf("old version: got %v", err)
	}
	if status, code := f.accept(old.Token, "alice"); status != http.StatusOK {
		t.Errorf("the link should still work: got %d %s", status, code)
	}
}

func TestEditFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		breakIt   func(f *fixture, old Record)
		linkWorks bool
	}{
		"revoking fails": {
			func(f *fixture, _ Record) { f.flaky.revokeErr = errors.New("unavailable") }, true,
		},
		// Another admin's edit is saved first.
		"already replaced": {func(f *fixture, old Record) {
			f.flaky.beforeRevoke = func() {
				f.flaky.beforeRevoke = nil
				other := old.Payload
				other.ID = invite.NewPayload("", "", nil, f.now, f.now).ID
				signed := f.key.SignPayload(other)
				if err := f.store.Replace(f.t.Context(), old.Key, "Other", old.Signed.Payload, signed); err != nil {
					f.t.Error(err)
				}
			}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.mustSignIn()
			old := f.create("jellyfin-users")
			d, _ := f.draft(old.Key, "jellyfin-users", "romm-users")
			tc.breakIt(f, old)
			if status, _ := f.sign(d); status == http.StatusOK {
				t.Error("the edit should fail")
			}
			if groups := f.only().Payload.Groups; len(groups) != 1 {
				t.Errorf("the failed edit was saved: %v", groups)
			}
			if code := f.lookup(old.Token); (code == "") != tc.linkWorks {
				t.Errorf("lookup: got %q", code)
			}
		})
	}
}

func TestUsedInvitesCannotBeEdited(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	old := f.create("jellyfin-users")
	d, _ := f.draft(old.Key, "romm-users")
	if status, code := f.accept(old.Token, "alice"); status != http.StatusOK {
		t.Fatalf("accept: got %d %s", status, code)
	}
	if _, code := f.sign(d); code != api.CodeRedeemed {
		t.Errorf("got %q", code)
	}
}

func TestDelete(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	record := f.create("jellyfin-users")
	path := "/admin/api/invites/" + record.Key + "/delete"
	f.flaky.revokeErr = errors.New("unavailable")
	if status, _ := f.post(path, struct{}{}, nil); status != http.StatusServiceUnavailable {
		t.Errorf("revoking failed, but delete returned %d", status)
	}
	f.only() // Still there, since it can still be used.
	f.flaky.revokeErr = nil
	if status, code := f.post(path, struct{}{}, nil); status != http.StatusOK {
		t.Fatalf("got %d %s", status, code)
	}
	if err := f.flaky.Verify(t.Context(), record.Signed); err == nil {
		t.Error("the deleted invite wasn't revoked")
	}
	if code := f.lookup(record.Token); code != codeLinkUnusable {
		t.Errorf("lookup: got %q", code)
	}
}

func TestExpiredAndUsedInvitesCanBeDeleted(t *testing.T) {
	for _, state := range []string{"expired", "used"} {
		f := newFixture(t)
		f.mustSignIn()
		record := f.create("jellyfin-users")
		if state == "used" {
			f.accept(record.Token, "alice")
		} else {
			// Not so late that the session has ended too.
			f.now = time.Unix(record.Payload.ExpiresAt, 0)
			f.mustSignIn()
		}
		if status, code := f.post("/admin/api/invites/"+record.Key+"/delete", struct{}{}, nil); status != http.StatusOK {
			t.Errorf("%s: got %d %s", state, status, code)
		}
	}
}

func TestSetLabelKeepsSignature(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	record := f.create("jellyfin-users")
	path := "/admin/api/invites/" + record.Key + "/label"
	if status, _ := f.post(path, map[string]string{"label": `<b>"Bob"</b>`}, nil); status != http.StatusOK {
		t.Fatalf("got %d", status)
	}
	got := f.only()
	if got.Label != `<b>"Bob"</b>` || !bytes.Equal(got.Signed.Payload, record.Signed.Payload) {
		t.Errorf("got %+v", got)
	}
	if strings.Contains(f.do(http.MethodGet, "/admin", "").body, "<b>") {
		t.Error("the label isn't escaped")
	}
	for _, label := range []string{" ", strings.Repeat("a", maxLabel+1)} {
		if status, _ := f.post(path, map[string]string{"label": label}, nil); status != http.StatusBadRequest {
			t.Errorf("label %q: got %d", label, status)
		}
	}
}

func TestDraftsAreChecked(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	for _, groups := range [][]string{nil, {"full-admin"}, {"seerr-users"}} {
		if _, status := f.draft("", groups...); status != http.StatusBadRequest {
			t.Errorf("%v: got %d", groups, status)
		}
	}
	for _, offset := range []time.Duration{-time.Hour, 0, invite.MaxLifetime + time.Hour} {
		status, _ := f.post("/admin/api/drafts", map[string]any{
			"label": "x", "groups": []string{"romm-users"}, "expiresAt": f.now.Add(offset).Unix(),
		}, nil)
		if status != http.StatusBadRequest {
			t.Errorf("expiry %s from now: got %d", offset, status)
		}
	}
}

func TestDraftsAreSingleUseAndNeedAValidSignature(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	first, _ := f.draft("", "romm-users")
	second, _ := f.draft("", "jellyfin-users")
	// A signature for one draft can't be used for another.
	status, code := f.post("/admin/api/drafts/"+first.ID+"/sign", map[string]any{
		"assertion": f.key.Sign(second.Payload).Assertion,
	}, nil)
	if status == http.StatusOK || code != api.CodeInvalidInvite {
		t.Errorf("wrong signature: got %d %s", status, code)
	}
	if status, _ := f.sign(first); status == http.StatusOK {
		t.Error("a draft was used twice")
	}
	f.now = f.now.Add(loginLifetime)
	if status, _ := f.sign(second); status == http.StatusOK {
		t.Error("an old draft was used")
	}
}

func TestAdminNeedsSignIn(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/admin", "/admin/new", "/admin/keys", "/admin/invites/x"} {
		if resp := f.do(http.MethodGet, path, ""); resp.header.Get("Location") != "/admin/login" {
			t.Errorf("%s: got %d", path, resp.status)
		}
	}
	for _, path := range []string{"drafts", "drafts/x/sign", "invites/x/label", "invites/x/delete", "keys"} {
		if resp := f.do(http.MethodPost, "/admin/api/"+path, "{}"); resp.status != http.StatusUnauthorized {
			t.Errorf("%s: got %d", path, resp.status)
		}
	}
}

func TestSessionsEnd(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	if status := f.do(http.MethodGet, "/admin", "").status; status != http.StatusOK {
		t.Errorf("signed in: got %d", status)
	}
	f.do(http.MethodPost, "/admin/logout", "")
	if status := f.do(http.MethodGet, "/admin", "").status; status != http.StatusFound {
		t.Errorf("signed out: got %d", status)
	}
	f.mustSignIn()
	f.now = f.now.Add(sessionLifetime)
	if status := f.do(http.MethodGet, "/admin", "").status; status != http.StatusFound {
		t.Errorf("expired: got %d", status)
	}
}

func TestFullStoreDropsOldestEntry(t *testing.T) {
	now := time.Now()
	e := newExpiring[int](time.Hour, func() time.Time { return now })
	first := e.add(0)
	now = now.Add(time.Second)
	second := e.add(1)
	for range maxEntries - 1 {
		now = now.Add(time.Millisecond)
		e.add(2)
	}
	if _, ok := e.get(first); ok {
		t.Error("the oldest entry was kept")
	}
	if _, ok := e.get(second); !ok {
		t.Error("a newer entry was dropped")
	}
}

func TestSignInIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		change func(p *idp)
	}{
		"not an admin":   {http.StatusForbidden, func(p *idp) { p.groups = []string{"jellyfin-users"} }},
		"no groups":      {http.StatusForbidden, func(p *idp) { p.groups = nil }},
		"wrong nonce":    {http.StatusBadRequest, func(p *idp) { p.nonce = "other" }},
		"different user": {http.StatusBadRequest, func(p *idp) { p.infoSub = "other" }},
		"untrusted key": {http.StatusBadRequest, func(p *idp) {
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				p.t.Fatal(err)
			}
			p.key = key
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			tc.change(f.idp)
			if resp := f.signIn(); resp.status != tc.status {
				t.Errorf("got %d", resp.status)
			}
			if status := f.do(http.MethodGet, "/admin", "").status; status != http.StatusFound {
				t.Error("a session was started")
			}
		})
	}
}

func TestSignInStateIsCheckedOnce(t *testing.T) {
	f := newFixture(t)
	state := f.startSignIn()
	if resp := f.do(http.MethodGet, "/admin/callback?code=c&state=other", ""); resp.status != http.StatusBadRequest {
		t.Errorf("wrong state: got %d", resp.status)
	}
	if resp := f.do(http.MethodGet, "/admin/callback?code=c&state="+state, ""); resp.status != http.StatusBadRequest {
		t.Errorf("second attempt: got %d", resp.status)
	}
}

func TestCrossSiteRequestsAreRefused(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	record := f.create("jellyfin-users")
	for _, headers := range [][]string{{"Sec-Fetch-Site", "cross-site"}, {"Sec-Fetch-Site", "same-site"}, {"Origin", "https://evil.example"}} {
		resp := f.do(http.MethodPost, "/admin/api/invites/"+record.Key+"/delete", "{}", headers...)
		if resp.status != http.StatusForbidden {
			t.Errorf("%v: got %d", headers, resp.status)
		}
	}
	f.only()
}

var inlineCode = regexp.MustCompile(`<style|<script>|\s(style|on[a-z]+)=`)

func TestSecurityHeaders(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/invite", "/admin", "/static/style.css", "/missing"} {
		h := f.do(http.MethodGet, path, "").header
		if h.Get("Content-Security-Policy") != contentSecurityPolicy || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: got %v", path, h)
		}
		if !strings.HasPrefix(path, "/static/") && h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: got Cache-Control %q", path, h.Get("Cache-Control"))
		}
	}
	f.mustSignIn()
	f.create("jellyfin-users")
	for _, path := range []string{"/invite", "/admin", "/admin/new", "/admin/keys", "/admin/invites/" + f.only().Key} {
		resp := f.do(http.MethodGet, path, "")
		// The policy blocks these, so they would silently do nothing.
		if resp.status != http.StatusOK || inlineCode.MatchString(resp.body) {
			t.Errorf("%s: got %d, or it has inline code", path, resp.status)
		}
	}
}

func TestPublicRequestsAreRateLimited(t *testing.T) {
	f := newFixture(t)
	lookup := func(forwarded string) int {
		return f.do(http.MethodPost, "/api/invite/lookup", `{"token":"x"}`, "X-Forwarded-For", forwarded).status
	}
	for i := range 20 {
		// Clients can put anything before the address that Traefik adds.
		if status := lookup(fmt.Sprintf("10.0.0.%d, 203.0.113.1", i)); status == http.StatusTooManyRequests {
			t.Fatalf("limited after %d requests", i)
		}
	}
	if status := lookup("spoofed, 203.0.113.1"); status != http.StatusTooManyRequests {
		t.Errorf("got %d", status)
	}
	if status := lookup("203.0.113.2"); status == http.StatusTooManyRequests {
		t.Error("one client's limit affected another")
	}
}

// TestTokensAreNotLogged can't run alongside tests that use the logger.
func TestTokensAreNotLogged(t *testing.T) {
	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(original) })

	f := newFixture(t)
	f.mustSignIn()
	record := f.create("jellyfin-users")
	f.lookup(record.Token)
	f.do(http.MethodPost, "/api/invite/lookup", `{"`+record.Token+`":1}`)
	f.do(http.MethodPost, "/api/invite/accept", `{"token":"`+record.Token+`"`)
	f.accept(record.Token, "release-bot")
	f.accept(record.Token, "alice")
	f.accept(record.Token, "mallory")
	if logs.Len() == 0 {
		t.Error("nothing was logged, so this tested nothing")
	}
	if strings.Contains(logs.String(), record.Token) {
		t.Errorf("the token was logged: %s", logs.String())
	}
}

func TestDescribeKeyRejectsBadKeys(t *testing.T) {
	f := newFixture(t)
	f.mustSignIn()
	for _, body := range []any{
		map[string]any{"name": "", "credential": map[string]string{}},
		map[string]any{"name": "main", "credential": map[string]string{}},
	} {
		if status, _ := f.post("/admin/api/keys", body, nil); status != http.StatusBadRequest {
			t.Errorf("%v: got %d", body, status)
		}
	}
}
