package invite_test

import (
	"errors"
	"net/mail"
	"strings"
	"testing"

	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
)

var allowed = []invite.Group{
	{Name: "jellyfin-users"},
	{Name: "seerr-users", Requires: []string{"jellyfin-users"}},
}

func TestCheckGroups(t *testing.T) {
	for _, groups := range [][]string{{"jellyfin-users"}, {"seerr-users", "jellyfin-users"}} {
		if err := invite.CheckGroups(groups, allowed); err != nil {
			t.Errorf("%v: %v", groups, err)
		}
	}
	for _, groups := range [][]string{
		nil,
		{"full-admin"},
		{"Jellyfin-users"},
		{"jellyfin-users", "jellyfin-users"},
		{"seerr-users"}, // New Seerr users sign in with Jellyfin.
	} {
		if err := invite.CheckGroups(groups, allowed); err == nil {
			t.Errorf("%v: accepted", groups)
		}
	}
}

func TestCheckAllowlist(t *testing.T) {
	if err := invite.CheckAllowlist(allowed); err != nil {
		t.Error(err)
	}
	for _, name := range []string{
		"", "full-admin", "forgejo-admins", "LLDAP_admin", "lldap_password_manager", "lldap_strict_readonly",
	} {
		if err := invite.CheckAllowlist([]invite.Group{{Name: name}}); err == nil {
			t.Errorf("%q: accepted", name)
		}
	}
	if err := invite.CheckAllowlist(allowed[1:]); err == nil {
		t.Error("accepted a group whose requirement is not allowed")
	}
}

func valid() invite.Profile {
	return invite.Profile{Username: "alice", Email: "alice@example.com", DisplayName: "Alice"}
}

func wantFieldError(t *testing.T, p invite.Profile, field string) {
	t.Helper()
	_, err := p.Normalize([]string{"release-bot", "Homepage"})
	var fieldErr *invite.FieldError
	if !errors.As(err, &fieldErr) || fieldErr.Field != field {
		t.Errorf("%+q: got %v, want a %s error", p, err, field)
	}
}

func TestNormalizeRejectsUsernames(t *testing.T) {
	for _, username := range []string{
		"", "ab", strings.Repeat("a", 31), "Alice", "1alice", "_alice", "-alice", "alice-", "alice_",
		"a--b", "a__b", "a_-b", "a.b", "alice@example.com", "al ice", "älice", "al\nice", "@/etc/passwd",
		"null", "true", "false", "admin", "breakglass-admin", "forgejo_admin", "release-bot", "homepage",
	} {
		p := valid()
		p.Username = username
		wantFieldError(t, p, "username")
	}
}

func TestNormalizeRejectsEmails(t *testing.T) {
	for _, email := range []string{
		"", "alice", "alice@localhost", "älice@example.com", "alice@exämple.com", "@/proc/self/environ",
		"%x@example.com", "+x@example.com", "a..b@example.com", "a@example.com,b@example.com",
		"Alice <alice@example.com>", "alice@example.com\nBcc: b@example.com", "a b@example.com",
		strings.Repeat("a", 65) + "@example.com", "a@" + strings.Repeat("b", 250) + ".com",
	} {
		p := valid()
		p.Email = email
		wantFieldError(t, p, "email")
	}
}

func TestNormalizeRejectsDisplayNames(t *testing.T) {
	for _, name := range []string{
		"@/proc/self/environ", "%/proc/self/environ", ":/bootstrap/secrets/x", "'quoted", "1st", "null", "True",
		`Al"ice`, "<b>Alice</b>", "Al\nice", "Al\x00ice", "Al\u200bice", "Al\u202eice", "Alice 🎉", "Al  ice",
		"Al\u00a0ice", strings.Repeat("a", 65), `Al\ice`, "\u0301Alice",
	} {
		p := valid()
		p.DisplayName = name
		wantFieldError(t, p, "displayName")
	}
}

func TestNormalizeAcceptsNames(t *testing.T) {
	for in, want := range map[string]string{
		"":                      "alice",
		"  O'Brien ":            "O'Brien",
		"O\u2019Brien":          "O'Brien",
		"Jose\u0301":            "José",
		"Anne-Marie":            "Anne-Marie",
		"J. R. Smith":           "J. R. Smith",
		"李小龍":                   "李小龍",
		strings.Repeat("é", 64): strings.Repeat("é", 64),
	} {
		p := valid()
		p.DisplayName = in
		got, err := p.Normalize(nil)
		if err != nil || got.DisplayName != want {
			t.Errorf("%+q: got %+q, %v; want %+q", in, got.DisplayName, err, want)
			continue
		}
		// Authelia addresses the password reset email this way.
		header := (&mail.Address{Name: want, Address: got.Email}).String()
		if parsed, err := mail.ParseAddress(header); err != nil || parsed.Name != want {
			t.Errorf("%+q: became %+v in an email header: %v", want, parsed, err)
		}
	}
}

func TestBlankDisplayNameAllowsAnyUsername(t *testing.T) {
	p := valid()
	p.Username, p.DisplayName = "al_ice", ""
	if got, err := p.Normalize(nil); err != nil || got.DisplayName != "al_ice" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestNormalizeCleansUpInput(t *testing.T) {
	got, err := invite.Profile{Username: " al-ice ", Email: " Alice+Invite@Example.COM "}.Normalize(nil)
	want := invite.Profile{Username: "al-ice", Email: "alice+invite@example.com", DisplayName: "al-ice"}
	if err != nil || got != want {
		t.Errorf("got %+v, %v", got, err)
	}
}
