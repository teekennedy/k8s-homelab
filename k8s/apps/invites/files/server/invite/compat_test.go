package invite_test

import (
	"regexp"
	"strings"
	"testing"

	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
)

// Each app's own rules, copied from its source at the version shown. When an
// app's rules change, or invites can grant access to a new app, update these.
var (
	usernameRules = map[string]*regexp.Regexp{
		// UserManager.ValidUsernameRegex, without its whitespace lookarounds:
		// our usernames never contain whitespace.
		"Jellyfin 12.4": regexp.MustCompile(`^[\p{L}\p{M}\p{Nd}\p{Pc} \-'._@+]+$`),
		// utils/validation.py USERNAME_PATTERN, plus its minimum length.
		"RomM 5.4.1": regexp.MustCompile(`^[a-zA-Z0-9_-]{3,255}$`),
		// userController.php USERNAME_PATTERN.
		"FreshRSS 1.30.4": regexp.MustCompile(`^([0-9a-zA-Z_][0-9a-zA-Z_.@\-]{1,38}|[0-9a-zA-Z])$`),
		// modules/validation/helpers.go, validUsernamePatternWithoutDots.
		"Forgejo 17.0.2": regexp.MustCompile(`^[\da-zA-Z][-\w]*$`),
		// constants/userSettings.ts, username.
		"SeerrNG 3.72.40": regexp.MustCompile(`^.{1,100}$`),
	}
	// Forgejo 17.0.2's invalidUsernamePattern.
	forgejoInvalid = regexp.MustCompile(`[-._]{2,}|[-._]$`)
	// RomM 5.4.1's utils/validation.py EMAIL_PATTERN.
	rommEmail = regexp.MustCompile(`^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}$`)
)

// SeerrNG 3.72.40's constants/userSettings.ts, email.
const seerrMaxEmail = 254

// TestUsernamesWorkInEveryApp tries every short name made of one character of
// each kind, plus the longest names.
func TestUsernamesWorkInEveryApp(t *testing.T) {
	candidates := []string{strings.Repeat("a", 30), strings.Repeat("a-", 14) + "a9"}
	names := []string{""}
	for range 6 {
		var next []string
		for _, name := range names {
			for _, c := range "aZ9_-.@" {
				next = append(next, name+string(c))
			}
		}
		names = next
		candidates = append(candidates, names...)
	}
	accepted := 0
	for _, name := range candidates {
		p := valid()
		p.Username = name
		if _, err := p.Normalize(nil); err != nil {
			continue
		}
		accepted++
		for app, rule := range usernameRules {
			if !rule.MatchString(name) {
				t.Errorf("%s rejects %q", app, name)
			}
		}
		if forgejoInvalid.MatchString(name) {
			t.Errorf("Forgejo rejects %q", name)
		}
	}
	if accepted < 10 {
		t.Errorf("only %d names were accepted, so this tested almost nothing", accepted)
	}
}

func TestEmailsWorkInEveryApp(t *testing.T) {
	longest := strings.Repeat("a", 64) + "@" + strings.Repeat(strings.Repeat("b", 60)+".", 3) + "exampl"
	if len(longest) != seerrMaxEmail {
		t.Fatalf("longest email is %d characters", len(longest))
	}
	for _, email := range []string{
		"a@b.co", "first.last@example.com", "a+tag@example.com", "a_b-c%d@mail.example.co.uk", longest,
	} {
		got, err := invite.Profile{Username: "alice", Email: email}.Normalize(nil)
		if err != nil {
			t.Errorf("%q: %v", email, err)
			continue
		}
		if !rommEmail.MatchString(got.Email) {
			t.Errorf("RomM rejects %q", got.Email)
		}
		if len(got.Email) > seerrMaxEmail {
			t.Errorf("%q is too long for Seerr", got.Email)
		}
	}
}
