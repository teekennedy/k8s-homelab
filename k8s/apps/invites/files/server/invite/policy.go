package invite

import (
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	minUsername    = 3
	maxUsername    = 30
	maxEmail       = 254
	maxEmailLocal  = 64
	maxDisplayName = 64
)

// These are limited to what every app that receives a field accepts; see
// compat_test.go. None allows a leading @, % or :, which bootstrap.sh's jo
// would read as a file name.
var (
	usernamePattern = regexp.MustCompile(`^[a-z][a-z0-9]*([_-][a-z0-9]+)*$`)
	// RomM's pattern, but starting with a letter or digit.
	emailPattern       = regexp.MustCompile(`^[a-z0-9][a-z0-9._%+-]*@[a-z0-9.-]+\.[a-z]{2,}$`)
	displayNamePattern = regexp.MustCompile(`^\p{L}[\p{L}\p{M}\p{Nd}.'-]*( [\p{L}\p{M}\p{Nd}.'-]+)*$`)
)

// literals are read as JSON values by jo, or as a missing value by bootstrap.sh.
var literals = []string{"null", "true", "false"}

// Group is a group that invites can grant.
type Group struct {
	Name string `json:"name"`
	// Requires lists groups that an invite must also grant.
	Requires []string `json:"requires,omitempty"`
}

// Profile is what an invitee chooses.
type Profile struct {
	Username    string `json:"username"`
	Email       string `json:"email"`
	DisplayName string `json:"displayName"`
}

// FieldError is a problem with one of the invitee's fields. Its message is
// shown to them.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string {
	return e.Field + ": " + e.Message
}

// CheckAllowlist rejects a group allowlist that could grant admin access.
func CheckAllowlist(allowed []Group) error {
	names := make([]string, 0, len(allowed))
	for _, g := range allowed {
		names = append(names, g.Name)
	}
	for _, g := range allowed {
		name := strings.ToLower(g.Name)
		if name == "" || strings.HasPrefix(name, "lldap_") || strings.Contains(name, "admin") {
			return fmt.Errorf("invites can't grant group %q", g.Name)
		}
		for _, required := range g.Requires {
			if !slices.Contains(names, required) {
				return fmt.Errorf("group %q requires %q, which is not allowed", g.Name, required)
			}
		}
	}
	return nil
}

// CheckGroups checks an invite's groups against the allowlist.
func CheckGroups(groups []string, allowed []Group) error {
	if len(groups) == 0 {
		return errors.New("choose at least one group")
	}
	for i, name := range groups {
		if slices.Contains(groups[:i], name) {
			return fmt.Errorf("group %q is listed twice", name)
		}
		at := slices.IndexFunc(allowed, func(g Group) bool { return g.Name == name })
		if at < 0 {
			return fmt.Errorf("invites can't grant group %q", name)
		}
		for _, required := range allowed[at].Requires {
			if !slices.Contains(groups, required) {
				return fmt.Errorf("group %q also needs %q", name, required)
			}
		}
	}
	return nil
}

// Normalize returns the profile as it will be saved, or a *FieldError.
func (p Profile) Normalize(reserved []string) (Profile, error) {
	username := strings.TrimSpace(p.Username)
	if err := checkUsername(username, reserved); err != nil {
		return Profile{}, err
	}
	email := strings.ToLower(strings.TrimSpace(p.Email))
	if err := checkEmail(email); err != nil {
		return Profile{}, err
	}
	name := norm.NFC.String(strings.TrimSpace(p.DisplayName))
	// Phones type a curly apostrophe by default.
	name = strings.ReplaceAll(name, "\u2019", "'")
	if name == "" {
		// Usernames can have underscores, so this would fail the check below.
		return Profile{Username: username, Email: email, DisplayName: username}, nil
	}
	if err := checkDisplayName(name); err != nil {
		return Profile{}, err
	}
	return Profile{Username: username, Email: email, DisplayName: name}, nil
}

func checkUsername(username string, reserved []string) error {
	if len(username) < minUsername || len(username) > maxUsername || !usernamePattern.MatchString(username) {
		return &FieldError{"username", fmt.Sprintf(
			"Use %d–%d lowercase letters and numbers, starting with a letter. You can put single hyphens or underscores between them.",
			minUsername, maxUsername,
		)}
	}
	isReserved := func(name string) bool { return strings.EqualFold(name, username) }
	if strings.Contains(username, "admin") || slices.Contains(literals, username) ||
		slices.ContainsFunc(reserved, isReserved) {
		return UsernameTaken()
	}
	return nil
}

// UsernameTaken is the error for a username that's in use or reserved.
func UsernameTaken() *FieldError {
	return &FieldError{"username", "That username isn't available."}
}

func checkEmail(email string) error {
	invalid := &FieldError{"email", "Enter a valid email address, like name@example.com."}
	if len(email) > maxEmail || !emailPattern.MatchString(email) {
		return invalid
	}
	if local, _, _ := strings.Cut(email, "@"); len(local) > maxEmailLocal {
		return invalid
	}
	// Catches what the pattern doesn't, such as consecutive dots.
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email {
		return invalid
	}
	return nil
}

func checkDisplayName(name string) error {
	if utf8.RuneCountInString(name) > maxDisplayName || !displayNamePattern.MatchString(name) ||
		slices.Contains(literals, strings.ToLower(name)) {
		return &FieldError{"displayName", fmt.Sprintf(
			"Use up to %d characters, starting with a letter: letters, numbers, single spaces, periods, apostrophes and hyphens.",
			maxDisplayName,
		)}
	}
	return nil
}
