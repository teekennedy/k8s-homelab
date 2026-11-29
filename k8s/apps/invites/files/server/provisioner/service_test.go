package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite/invitetest"
)

var (
	errCrash = errors.New("simulated crash")
	start    = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
)

// fakeDirectory is an in-memory LLDAP. before runs ahead of each call, and can
// make it fail or change something first. after can fail a call that worked.
type fakeDirectory struct {
	groups        map[string]int
	users         []DirectoryUser
	creates       int // Also makes UUIDs unique.
	before, after func(op string) error
}

func hook(f func(string) error, op string) error {
	if f == nil {
		return nil
	}
	return f(op)
}

func (d *fakeDirectory) Groups(context.Context) (map[string]int, error) {
	return d.groups, hook(d.before, "groups")
}

func (d *fakeDirectory) Users(context.Context) ([]DirectoryUser, error) {
	if err := hook(d.before, "users"); err != nil {
		return nil, err
	}
	out := slices.Clone(d.users)
	for i := range out {
		out[i].Groups = slices.Clone(out[i].Groups)
	}
	return out, nil
}

func (d *fakeDirectory) CreateUser(_ context.Context, u User) error {
	if err := hook(d.before, "create"); err != nil {
		return err
	}
	if find(d.users, u.ID) != nil {
		return &RejectedError{Message: "user exists"}
	}
	d.creates++
	d.users = append(d.users, DirectoryUser{
		ID: u.ID, UUID: fmt.Sprintf("uuid-%d", d.creates), Email: u.Email, DisplayName: u.DisplayName,
	})
	return hook(d.after, "create")
}

func (d *fakeDirectory) AddToGroup(_ context.Context, id string, group int) error {
	if err := hook(d.before, "group"); err != nil {
		return err
	}
	for name, groupID := range d.groups {
		if user := find(d.users, id); user != nil && groupID == group {
			if slices.Contains(user.Groups, name) {
				return &RejectedError{Message: "already a member"}
			}
			user.Groups = append(user.Groups, name)
		}
	}
	return hook(d.after, "group")
}

// fakeCluster stores encoded state, as the ConfigMap does.
type fakeCluster struct {
	mu            sync.Mutex
	users, ledger string
	version       int
	active        func() bool
	before, after func(op string) error
}

func (c *fakeCluster) Load(context.Context) (*State, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ParseState(c.users, c.ledger, fmt.Sprint(c.version))
}

func (c *fakeCluster) Save(_ context.Context, s *State) error {
	if err := hook(c.before, "save"); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if s.Version != fmt.Sprint(c.version) {
		return ErrConflict
	}
	users, ledger, err := s.Encode()
	if err != nil {
		return err
	}
	c.users, c.ledger = users, ledger
	c.version++
	return hook(c.after, "save")
}

func (c *fakeCluster) BootstrapActive(context.Context) (bool, error) {
	return c.active != nil && c.active(), nil
}

type fixture struct {
	*Service
	t       *testing.T
	key     *invitetest.Key
	dir     *fakeDirectory
	cluster *fakeCluster
	now     time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		t: t, key: invitetest.NewKey(t, "main"), now: start,
		dir: &fakeDirectory{
			groups: map[string]int{"jellyfin-users": 1, "seerr-users": 2, "romm-users": 3, "full-admin": 4},
			users:  []DirectoryUser{{ID: "bob", Email: "Bob@example.com", DisplayName: "Bob", Groups: []string{"full-admin"}}},
		},
		cluster: &fakeCluster{ledger: "{}"},
	}
	clock := func() time.Time { return f.now }
	signers := []invite.Signer{f.key.Signer("main")}
	verifier, err := invite.NewVerifier(invitetest.Origin, signers, clock)
	if err != nil {
		t.Fatal(err)
	}
	f.Service, err = New(Options{
		Verifier: verifier, Signers: signers,
		Allowed: []invite.Group{
			{Name: "jellyfin-users"},
			{Name: "seerr-users", Requires: []string{"jellyfin-users"}},
			{Name: "romm-users"},
			{Name: "freshrss-users"}, // Not in LLDAP.
		},
		Reserved:  func() ([]string, error) { return []string{"release-bot"}, nil },
		Directory: f.dir, Cluster: f.cluster, Now: clock,
		BootstrapWait: 50 * time.Millisecond, BootstrapPoll: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// request returns a valid request for alice. Each change is applied to the
// payload before it's signed.
func (f *fixture) request(changes ...func(*invite.Payload)) api.RedeemRequest {
	f.t.Helper()
	token := invite.NewToken()
	hash, err := invite.HashToken(token)
	if err != nil {
		f.t.Fatal(err)
	}
	p := invite.NewPayload(invitetest.RPID, hash, []string{"jellyfin-users", "seerr-users"}, f.now, f.now.Add(time.Hour))
	for _, change := range changes {
		change(&p)
	}
	return api.RedeemRequest{
		Invite: f.key.SignPayload(p), Token: token,
		Profile: invite.Profile{Username: "alice", Email: "alice@example.com", DisplayName: "Alice O'Brien"},
	}
}

func (f *fixture) state() *State {
	f.t.Helper()
	s, err := f.cluster.Load(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fixture) wantCreated() {
	f.t.Helper()
	user := find(f.dir.users, "alice")
	if user == nil || !matches(*user, User{Email: "alice@example.com", DisplayName: "Alice O'Brien"}) ||
		len(user.Groups) != 2 || !subset([]string{"jellyfin-users", "seerr-users"}, user.Groups) {
		f.t.Errorf("wrong user in LLDAP: %+v", user)
	}
	s := f.state()
	if len(s.Users) != 1 || len(s.Ledger.Redemptions) != 1 || s.Ledger.Redemptions[0].Status != Complete {
		f.t.Errorf("wrong state: %d users, ledger %+v", len(s.Users), s.Ledger)
	}
}

func (f *fixture) wantNothingSaved() {
	f.t.Helper()
	if s := f.state(); len(s.Users) != 0 || len(s.Ledger.Redemptions) != 0 {
		f.t.Errorf("state was saved: %s, %+v", s.Users, s.Ledger)
	}
}

func (f *fixture) wantPending() {
	f.t.Helper()
	s := f.state()
	if len(s.Users) != 1 || len(s.Ledger.Redemptions) != 1 || s.Ledger.Redemptions[0].Status != Pending {
		f.t.Errorf("want one pending redemption and its user: %s, %+v", s.Users, s.Ledger)
	}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || apiErr.Code != code {
		t.Fatalf("got %v, want code %s", err, code)
	}
}

func wantField(t *testing.T, err error, field string) {
	t.Helper()
	wantCode(t, err, api.CodeInvalidField)
	var apiErr *api.Error
	if errors.As(err, &apiErr) && apiErr.Field != field {
		t.Errorf("got field %q, want %q", apiErr.Field, field)
	}
}

func TestRedeemCreatesUser(t *testing.T) {
	f := newFixture(t)
	req := f.request()
	got, err := f.Redeem(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Profile != req.Profile {
		t.Errorf("got %+v", got.Profile)
	}
	f.wantCreated()

	// bootstrap.sh acts on any other field.
	var saved map[string]any
	if err := json.Unmarshal(f.state().Users[0], &saved); err != nil {
		t.Fatal(err)
	}
	for field := range saved {
		if !slices.Contains([]string{"id", "email", "displayName", "groups"}, field) {
			t.Errorf("saved unexpected field %q", field)
		}
	}
	if r := f.state().Ledger.Redemptions[0]; r.Signer != "main" || strings.Contains(f.cluster.ledger, req.Token) {
		t.Errorf("wrong signer, or the ledger holds the token: %+v", r)
	}
}

func TestRedeemIsSingleUse(t *testing.T) {
	f := newFixture(t)
	req := f.request()
	if _, err := f.Redeem(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Redeem(t.Context(), req); err != nil {
		t.Errorf("repeating the same request should succeed: %v", err)
	}
	if f.dir.creates != 1 {
		t.Errorf("created %d users", f.dir.creates)
	}
	req.Profile.Username = "mallory"
	_, err := f.Redeem(t.Context(), req)
	wantCode(t, err, api.CodeRedeemed)
	wantCode(t, f.Verify(t.Context(), req.Invite), api.CodeRedeemed)
}

func TestEditedInvitesShareOneUse(t *testing.T) {
	f := newFixture(t)
	first := f.request()
	if _, err := f.Redeem(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	hash, err := invite.HashToken(first.Token)
	if err != nil {
		t.Fatal(err)
	}
	edited := f.request(func(p *invite.Payload) { p.TokenHash = hash })
	edited.Token = first.Token
	_, err = f.Redeem(t.Context(), edited)
	wantCode(t, err, api.CodeRedeemed)
}

func TestRedeemRejectsBadInvites(t *testing.T) {
	for name, tc := range map[string]struct {
		code   string
		change func(*invite.Payload)
	}{
		"expired":       {api.CodeExpired, func(p *invite.Payload) { p.CreatedAt -= 7200; p.ExpiresAt = p.CreatedAt + 60 }},
		"admin group":   {api.CodeInvalidInvite, func(p *invite.Payload) { p.Groups = []string{"full-admin"} }},
		"no groups":     {api.CodeInvalidInvite, func(p *invite.Payload) { p.Groups = []string{} }},
		"only Seerr":    {api.CodeInvalidInvite, func(p *invite.Payload) { p.Groups = []string{"seerr-users"} }},
		"too long":      {api.CodeInvalidInvite, func(p *invite.Payload) { p.ExpiresAt += 40 * 86400 }},
		"other service": {api.CodeInvalidInvite, func(p *invite.Payload) { p.Audience = "other" }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			_, err := f.Redeem(t.Context(), f.request(tc.change))
			wantCode(t, err, tc.code)
			f.wantNothingSaved()
		})
	}
}

func TestWrongTokenRevealsNothing(t *testing.T) {
	f := newFixture(t)
	f.dir.before = func(op string) error {
		t.Errorf("called LLDAP (%s) without a valid token", op)
		return nil
	}
	req := f.request()
	req.Token = invite.NewToken()
	req.Profile.Username = "bob"
	_, err := f.Redeem(t.Context(), req)
	wantCode(t, err, api.CodeInvalidInvite)
}

func TestRedeemRejectsTakenDetails(t *testing.T) {
	for name, tc := range map[string]struct {
		field  string
		change func(*invite.Profile)
	}{
		"username":       {"username", func(p *invite.Profile) { p.Username = "bob" }},
		"reserved":       {"username", func(p *invite.Profile) { p.Username = "release-bot" }},
		"email":          {"email", func(p *invite.Profile) { p.Email = "BOB@example.com" }},
		"saved username": {"username", func(p *invite.Profile) { p.Username = "carol" }},
		"saved email":    {"email", func(p *invite.Profile) { p.Email = "carol@example.com" }},
		"old username":   {"username", func(p *invite.Profile) { p.Username = "dave" }},
		"file name":      {"displayName", func(p *invite.Profile) { p.DisplayName = "%/proc/self/environ" }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.cluster.users = `{"id":"carol","email":"Carol@example.com"}`
			// Dave was removed, but his name stays used.
			f.cluster.ledger = `{"redemptions":[{"tokenHash":"x","username":"dave","status":"complete"}]}`
			req := f.request()
			tc.change(&req.Profile)
			_, err := f.Redeem(t.Context(), req)
			wantField(t, err, tc.field)
			if f.dir.creates != 0 || len(f.state().Users) != 1 {
				t.Error("something was created or saved")
			}
		})
	}
}

// TestCrashes fails each external call in turn, both before and after it takes
// effect. A retry and Reconcile must each recover.
func TestCrashes(t *testing.T) {
	for _, when := range []string{"before", "after"} {
		for _, recovery := range []string{"retry", "reconcile"} {
			for n := 1; ; n++ {
				crashed := false
				t.Run(fmt.Sprintf("%s call %d, %s", when, n, recovery), func(t *testing.T) {
					crashed = testCrash(t, when, recovery, n)
				})
				if !crashed {
					if n < 4 {
						t.Errorf("only %d calls were tested", n-1)
					}
					break
				}
			}
		}
	}
}

func testCrash(t *testing.T, when, recovery string, n int) (crashed bool) {
	t.Helper()
	f := newFixture(t)
	calls := 0
	crash := func(string) error {
		calls++
		if calls >= n { // Everything fails after a crash.
			crashed = true
			return errCrash
		}
		return nil
	}
	set := func(h func(string) error) {
		if when == "before" {
			f.dir.before, f.cluster.before = h, h
		} else {
			f.dir.after, f.cluster.after = h, h
		}
	}
	req := f.request()
	set(crash)
	_, err := f.Redeem(t.Context(), req)
	set(nil)
	if !crashed {
		if err != nil {
			t.Fatal(err)
		}
		return false
	}
	if recovery == "reconcile" {
		if err := f.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Redeem(t.Context(), req); err != nil {
		t.Fatalf("after %s: %v", recovery, err)
	}
	f.wantCreated()
	if f.dir.creates != 1 {
		t.Errorf("created %d users", f.dir.creates)
	}
	return true
}

func TestPendingInviteKeepsItsDetails(t *testing.T) {
	f := newFixture(t)
	f.cluster.active = func() bool { return true }
	req := f.request()
	if _, err := f.Redeem(t.Context(), req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want a timeout", err)
	}
	if f.dir.creates != 0 {
		t.Error("created a user that the running bootstrap Job could delete")
	}
	if len(f.state().Users) != 1 {
		t.Error("the user must be saved before waiting, so that later Jobs keep them")
	}
	other := req
	other.Profile.Username = "mallory"
	_, err := f.Redeem(t.Context(), other)
	wantCode(t, err, api.CodeInProgress)
	wantCode(t, f.Verify(t.Context(), req.Invite), api.CodeInProgress)

	// It can finish even after the invite expires.
	f.cluster.active = nil
	f.now = f.now.Add(2 * time.Hour)
	if _, err := f.Redeem(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	f.wantCreated()
}

func TestBootstrapCreatesUserFirst(t *testing.T) {
	f := newFixture(t)
	f.dir.before = func(op string) error {
		if op == "create" {
			f.dir.users = append(f.dir.users, DirectoryUser{
				ID: "alice", UUID: "bootstrap", Email: "alice@example.com", DisplayName: "Alice O'Brien",
				Groups: []string{"jellyfin-users"},
			})
		}
		return nil
	}
	if _, err := f.Redeem(t.Context(), f.request()); err != nil {
		t.Fatal(err)
	}
	f.wantCreated()
	if uuid := f.state().Ledger.Redemptions[0].UserUUID; uuid != "bootstrap" {
		t.Errorf("saved UUID %q", uuid)
	}
}

// TestNeverChangesSomeoneElse adds another user with the same username after
// ours is saved. If their email is different, keeping our entry would make
// bootstrap give that user the invitee's email address, which can reset their
// password. If it's the same, the user may be ours, so bootstrap must not
// delete them.
func TestNeverChangesSomeoneElse(t *testing.T) {
	for name, tc := range map[string]struct {
		other DirectoryUser
		undo  bool
	}{
		"different email": {DirectoryUser{Email: "other@example.com", DisplayName: "Alice O'Brien"}, true},
		"different name":  {DirectoryUser{Email: "alice@example.com", DisplayName: "Other"}, false},
		"more groups": {DirectoryUser{
			Email: "alice@example.com", DisplayName: "Alice O'Brien", Groups: []string{"full-admin"},
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			other := tc.other
			other.ID, other.UUID = "alice", "other"
			f.cluster.after = func(string) error {
				f.cluster.after = nil
				f.dir.users = append(f.dir.users, other)
				return nil
			}
			_, err := f.Redeem(t.Context(), f.request())
			if tc.undo {
				wantField(t, err, "username")
				f.wantNothingSaved()
			} else {
				if !errors.Is(err, errUnclear) {
					t.Errorf("got %v", err)
				}
				f.wantPending()
			}
			got := find(f.dir.users, "alice")
			if got.Email != other.Email || got.DisplayName != other.DisplayName || !slices.Equal(got.Groups, other.Groups) {
				t.Errorf("changed the other user: %+v", got)
			}
		})
	}
}

// interrupted returns a fixture whose account was created, but whose
// redemption stopped before adding its groups.
func interrupted(t *testing.T) (f *fixture, req api.RedeemRequest) {
	t.Helper()
	f = newFixture(t)
	f.dir.before = func(op string) error {
		if op == "group" {
			return errCrash
		}
		return nil
	}
	req = f.request()
	if _, err := f.Redeem(t.Context(), req); !errors.Is(err, errCrash) {
		t.Fatalf("got %v", err)
	}
	f.dir.before = nil
	f.wantPending()
	return f, req
}

// TestChangedAccountIsFinished changes our account before its redemption
// finishes. Undoing it would make bootstrap delete the account.
func TestChangedAccountIsFinished(t *testing.T) {
	for name, change := range map[string]func(*DirectoryUser){
		"email":  func(u *DirectoryUser) { u.Email = "fixed@example.com" },
		"name":   func(u *DirectoryUser) { u.DisplayName = "Alice" },
		"groups": func(u *DirectoryUser) { u.Groups = append(u.Groups, "full-admin") },
	} {
		t.Run(name, func(t *testing.T) {
			f, req := interrupted(t)
			user := find(f.dir.users, "alice")
			change(user)
			want := *user
			if err := f.Reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := find(f.dir.users, "alice")
			if got.UUID != want.UUID || got.Email != want.Email || got.DisplayName != want.DisplayName ||
				!subset(want.Groups, got.Groups) || !subset([]string{"jellyfin-users", "seerr-users"}, got.Groups) {
				t.Errorf("got %+v, want %+v with the invite's groups", got, want)
			}
			if s := f.state(); len(s.Users) != 1 || s.Ledger.Redemptions[0].Status != Complete {
				t.Errorf("wrong state: %s, %+v", s.Users, s.Ledger)
			}
			req.Profile.Username = "mallory"
			_, err := f.Redeem(t.Context(), req)
			wantCode(t, err, api.CodeRedeemed)
		})
	}
}

// TestIdentifiedAccountIsNeverUndone replaces or deletes our account before
// its redemption finishes. Its token must not work again.
func TestIdentifiedAccountIsNeverUndone(t *testing.T) {
	t.Run("replaced", func(t *testing.T) {
		f, _ := interrupted(t)
		*find(f.dir.users, "alice") = DirectoryUser{ID: "alice", UUID: "other", Email: "other@example.com"}
		if err := f.Reconcile(t.Context()); !errors.Is(err, errUnclear) {
			t.Errorf("got %v", err)
		}
		f.wantPending()
		if groups := find(f.dir.users, "alice").Groups; len(groups) != 0 {
			t.Errorf("added the other user to %v", groups)
		}
	})
	t.Run("deleted, and can't be created again", func(t *testing.T) {
		f, _ := interrupted(t)
		f.dir.users = f.dir.users[:1]
		f.dir.before = func(op string) error {
			if op == "create" {
				return &RejectedError{Message: "no"}
			}
			return nil
		}
		if err := f.Reconcile(t.Context()); err == nil {
			t.Error("expected an error")
		}
		f.wantPending()
	})
	t.Run("deleted", func(t *testing.T) {
		f, _ := interrupted(t)
		old := f.state().Ledger.Redemptions[0].UserUUID
		f.dir.users = f.dir.users[:1]
		if err := f.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.wantCreated()
		if uuid := f.state().Ledger.Redemptions[0].UserUUID; uuid == old || uuid != find(f.dir.users, "alice").UUID {
			t.Errorf("saved UUID %q, was %q", uuid, old)
		}
	})
}

func TestAccounts(t *testing.T) {
	f, req := interrupted(t)
	accounts := func() map[string]api.Account {
		t.Helper()
		out, err := f.Accounts(t.Context(), api.AccountsRequest{Tokens: []string{"malformed", invite.NewToken(), req.Token}})
		if err != nil {
			t.Fatal(err)
		}
		return out.Accounts
	}
	if got := accounts(); len(got) != 0 {
		t.Errorf("pending: got %+v", got)
	}
	if err := f.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	hash, err := invite.HashToken(req.Token)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]api.Account{hash: {Username: "alice", Groups: []string{"jellyfin-users", "seerr-users"}}}
	if got := accounts(); !reflect.DeepEqual(got, want) {
		t.Errorf("complete: got %+v", got)
	}
	f.cluster.users = ""
	want[hash] = api.Account{Username: "alice", Removed: true}
	if got := accounts(); !reflect.DeepEqual(got, want) {
		t.Errorf("removed: got %+v", got)
	}
}

func TestRejectedCreateIsUndone(t *testing.T) {
	f := newFixture(t)
	f.dir.before = func(op string) error {
		if op == "create" {
			return &RejectedError{Message: "no"}
		}
		return nil
	}
	req := f.request()
	_, err := f.Redeem(t.Context(), req)
	wantCode(t, err, api.CodeUnavailable)
	f.wantNothingSaved()

	f.dir.before = nil
	if _, err := f.Redeem(t.Context(), req); err != nil {
		t.Fatalf("the invite should still work: %v", err)
	}
}

// TestUnconfirmedRejectionIsKept rejects the create, then also fails the
// lookup. The user may exist, so undoing could let bootstrap delete them.
func TestUnconfirmedRejectionIsKept(t *testing.T) {
	for name, lookupErr := range map[string]error{
		"network error": errCrash,
		"rejection":     &RejectedError{Message: "lookup refused"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			created := false
			f.dir.before = func(op string) error {
				switch {
				case op == "create":
					created = true
					return &RejectedError{Message: "no"}
				case created && op == "users":
					return lookupErr
				}
				return nil
			}
			if _, err := f.Redeem(t.Context(), f.request()); err == nil {
				t.Fatal("expected an error")
			}
			if s := f.state(); len(s.Users) != 1 || s.Ledger.Redemptions[0].Status != Pending {
				t.Error("undid a redemption whose outcome is unknown")
			}
		})
	}
}

func TestSaveConflictsAreRetried(t *testing.T) {
	f := newFixture(t)
	f.cluster.before = func(string) error {
		f.cluster.before = nil
		// An admin edits users.json at the same moment.
		f.cluster.users = `{"id":"carol","firstName":"Carol"}`
		f.cluster.version++
		return nil
	}
	if _, err := f.Redeem(t.Context(), f.request()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.cluster.users, `"firstName": "Carol"`) || !strings.Contains(f.cluster.users, `"alice"`) {
		t.Errorf("lost a user: %s", f.cluster.users)
	}
}

func TestConcurrentRedemptions(t *testing.T) {
	f := newFixture(t)
	const attempts = 8
	errs := make(chan error, attempts)
	for range attempts {
		req := f.request() // Different invites, same username.
		go func() {
			_, err := f.Redeem(context.Background(), req)
			errs <- err
		}()
	}
	succeeded := 0
	for range attempts {
		if err := <-errs; err == nil {
			succeeded++
		}
	}
	if succeeded != 1 {
		t.Errorf("%d redemptions succeeded, want 1", succeeded)
	}
	f.wantCreated()
}

func TestHandEditedGroupsAreNotGranted(t *testing.T) {
	f := newFixture(t)
	f.cluster.users = `{"id":"alice","email":"alice@example.com","displayName":"A","groups":["full-admin"]}`
	f.cluster.ledger = `{"redemptions":[{"tokenHash":"x","username":"alice","status":"pending"}]}`
	if err := f.Reconcile(t.Context()); err == nil {
		t.Error("expected an error")
	}
	if f.dir.creates != 0 {
		t.Error("created a user with a group that isn't allowed")
	}
}

func TestRevoke(t *testing.T) {
	f := newFixture(t)
	req := f.request()
	for range 2 {
		if status, err := f.Revoke(t.Context(), req.Invite); err != nil || status != api.Revoked {
			t.Fatalf("got %q, %v", status, err)
		}
	}
	if n := len(f.state().Ledger.Revocations); n != 1 {
		t.Errorf("saved %d revocations", n)
	}
	_, err := f.Redeem(t.Context(), req)
	wantCode(t, err, api.CodeRevoked)
	wantCode(t, f.Verify(t.Context(), req.Invite), api.CodeRevoked)
}

func TestRevokeOutlastsUndo(t *testing.T) {
	f := newFixture(t)
	req := f.request()
	f.dir.before = func(op string) error {
		if op != "create" {
			return nil
		}
		if status, err := f.Revoke(t.Context(), req.Invite); err != nil || status != api.Redeemed {
			t.Errorf("pending invite: got %q, %v", status, err)
		}
		return &RejectedError{Message: "no"}
	}
	_, err := f.Redeem(t.Context(), req)
	wantCode(t, err, api.CodeUnavailable)
	f.dir.before = nil
	_, err = f.Redeem(t.Context(), req)
	wantCode(t, err, api.CodeRevoked)
}

func TestLinkWorksWithNewVersionAfterRevoke(t *testing.T) {
	f := newFixture(t)
	req := f.request()
	if _, err := f.Revoke(t.Context(), req.Invite); err != nil {
		t.Fatal(err)
	}
	hash, err := invite.HashToken(req.Token)
	if err != nil {
		t.Fatal(err)
	}
	edited := f.request(func(p *invite.Payload) { p.TokenHash = hash })
	edited.Token = req.Token
	if _, err := f.Redeem(t.Context(), edited); err != nil {
		t.Fatal(err)
	}
	if status, err := f.Revoke(t.Context(), edited.Invite); err != nil || status != api.Redeemed {
		t.Errorf("used invite: got %q, %v", status, err)
	}
}

func TestExpiredRevocationsAreDropped(t *testing.T) {
	f := newFixture(t)
	req := f.request()
	if _, err := f.Revoke(t.Context(), req.Invite); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(2 * time.Hour)
	if status, err := f.Revoke(t.Context(), req.Invite); err != nil || status != api.Expired {
		t.Errorf("expired invite: got %q, %v", status, err)
	}
	if _, err := f.Revoke(t.Context(), f.request().Invite); err != nil {
		t.Fatal(err)
	}
	if n := len(f.state().Ledger.Revocations); n != 1 {
		t.Errorf("kept %d revocations", n)
	}
}

func TestRevokeNeedsAValidSignature(t *testing.T) {
	f := newFixture(t)
	forged := f.request().Invite
	forged.Payload = f.request().Invite.Payload
	_, err := f.Revoke(t.Context(), forged)
	wantCode(t, err, api.CodeInvalidInvite)

	other := invitetest.NewKey(t, "other").Sign(forged.Payload)
	if status, err := f.Revoke(t.Context(), other); err != nil || status != api.SignerRemoved {
		t.Errorf("unknown key: got %q, %v", status, err)
	}
	if len(f.state().Ledger.Revocations) != 0 {
		t.Error("forged invites must not fill the ledger")
	}
}

func TestRevokeWorksAfterGroupIsDisallowed(t *testing.T) {
	f := newFixture(t)
	req := f.request(func(p *invite.Payload) { p.Groups = []string{"forgejo-users"} })
	if status, err := f.Revoke(t.Context(), req.Invite); err != nil || status != api.Revoked {
		t.Errorf("got %q, %v", status, err)
	}
}

func TestRedeemIsRateLimited(t *testing.T) {
	f := newFixture(t)
	req := f.request()
	req.Profile.Username = "bob"
	for range 10 {
		_, err := f.Redeem(t.Context(), req)
		wantCode(t, err, api.CodeInvalidField)
	}
	_, err := f.Redeem(t.Context(), req)
	wantCode(t, err, api.CodeRateLimited)
	if _, err := f.Redeem(t.Context(), f.request()); err != nil {
		t.Errorf("other invites must not be limited: %v", err)
	}
}

func TestConfigListsOnlyExistingGroups(t *testing.T) {
	f := newFixture(t)
	names := func() string {
		config, err := f.Config(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range config.Groups {
			out = append(out, g.Name)
		}
		return strings.Join(out, " ")
	}
	if got := names(); got != "jellyfin-users seerr-users romm-users" {
		t.Errorf("got %q", got)
	}
	delete(f.dir.groups, "jellyfin-users")
	if got := names(); got != "romm-users" {
		t.Errorf("without a required group: got %q", got)
	}
}
