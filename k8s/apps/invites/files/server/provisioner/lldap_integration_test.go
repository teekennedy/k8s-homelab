package provisioner

import (
	"os"
	"testing"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
)

func (f *fixture) wantAllComplete() {
	f.t.Helper()
	for _, r := range f.state().Ledger.Redemptions {
		if r.Status != Complete || r.UserUUID == "" {
			f.t.Errorf("%s: %s, UUID %q", r.Username, r.Status, r.UserUUID)
		}
	}
}

// TestRealLLDAP redeems invites against the LLDAP server at LLDAP_TEST_URL,
// which needs an admin user called admin, with the password in
// LLDAP_TEST_PASSWORD, and the fixture's groups. It writes users.json to
// LLDAP_TEST_USERS, for testing with bootstrap.sh.
func TestRealLLDAP(t *testing.T) {
	url := os.Getenv("LLDAP_TEST_URL")
	if url == "" {
		t.Skip("LLDAP_TEST_URL is not set")
	}
	f := newFixture(t)
	real := NewLLDAP(url, "admin", os.Getenv("LLDAP_TEST_PASSWORD"))
	f.Directory = real
	for username, name := range map[string]string{"test-obrien": "O'Brien", "test-jose": "José"} {
		req := f.request()
		req.Profile.Username, req.Profile.DisplayName = username, name
		req.Profile.Email = username + "@example.com"
		if _, err := f.Redeem(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		// LLDAP compares emails without case, so this must be refused.
		duplicate := f.request()
		duplicate.Profile.Email = "TEST-OBRIEN@example.com"
		if username == "test-obrien" {
			_, err := f.Redeem(t.Context(), duplicate)
			wantField(t, err, "email")
			// LLDAP itself refuses it too, as a rejection.
			err = real.CreateUser(t.Context(), User{ID: "other", Email: duplicate.Profile.Email})
			if _, ok := err.(*RejectedError); !ok { //nolint:errorlint // It must not be wrapped.
				t.Errorf("duplicate email: got %v, want a RejectedError", err)
			}
		}
	}
	f.wantAllComplete()
	if path := os.Getenv("LLDAP_TEST_USERS"); path != "" {
		//nolint:gosec // G703: the path comes from whoever runs the test.
		if err := os.WriteFile(path, []byte(f.cluster.users), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := f.Redeem(t.Context(), api.RedeemRequest{})
	wantCode(t, err, api.CodeInvalidInvite)
}
