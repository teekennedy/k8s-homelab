// Package invite defines signed invites and the rules for redeeming them. The
// provisioner relies on it to distrust everything the web service sends.
package invite

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	// MaxLifetime is the longest an invite can be valid.
	MaxLifetime = 31 * 24 * time.Hour

	version         = 1
	challengePrefix = "msng-invite-v1\x00"
	idBytes         = 16
	tokenBytes      = 32
	// clockSkew is how far in the future createdAt may be.
	clockSkew = 5 * time.Minute
)

// encoding is strict so that each value has exactly one spelling.
var encoding = base64.RawURLEncoding.Strict()

// Payload is what an admin signs. Times are Unix seconds.
type Payload struct {
	Version   int      `json:"v"`
	Audience  string   `json:"aud"`
	ID        string   `json:"id"`
	TokenHash string   `json:"tokenHash"`
	Groups    []string `json:"groups"`
	CreatedAt int64    `json:"createdAt"`
	ExpiresAt int64    `json:"expiresAt"`
}

// Signed is a payload and the WebAuthn assertion over it. Payload holds the
// exact bytes that were signed.
type Signed struct {
	Payload   []byte          `json:"payload"`
	Assertion json.RawMessage `json:"assertion"`
}

// NewPayload returns an invite for a token, with a new ID.
func NewPayload(audience, tokenHash string, groups []string, created, expires time.Time) Payload {
	return Payload{
		Version:   version,
		Audience:  audience,
		ID:        randomString(idBytes),
		TokenHash: tokenHash,
		Groups:    groups,
		CreatedAt: created.Unix(),
		ExpiresAt: expires.Unix(),
	}
}

// NewToken returns the secret that goes in an invite link.
func NewToken() string {
	return randomString(tokenBytes)
}

// HashToken returns the form of a token that an invite carries.
func HashToken(token string) (string, error) {
	if !encodes(token, tokenBytes) {
		return "", errors.New("malformed token")
	}
	raw, err := encoding.DecodeString(token)
	if err != nil {
		return "", fmt.Errorf("decoding token: %w", err)
	}
	sum := sha256.Sum256(raw)
	return encoding.EncodeToString(sum[:]), nil
}

// Challenge returns the WebAuthn challenge that signs a payload.
func Challenge(payload []byte) []byte {
	sum := sha256.Sum256(append([]byte(challengePrefix), payload...))
	return sum[:]
}

// Expired reports whether the invite has expired.
func (p Payload) Expired(now time.Time) bool {
	return now.Unix() >= p.ExpiresAt
}

// ParsePayload decodes a payload and checks everything about it that can't
// change later. It doesn't check groups against the allowlist, or expiry.
func ParsePayload(raw []byte, audience string, now time.Time) (Payload, error) {
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Payload{}, fmt.Errorf("decoding payload: %w", err)
	}
	// One valid encoding per payload: this rejects unknown, duplicate,
	// reordered and differently-cased fields.
	canonical, err := json.Marshal(p)
	if err != nil {
		return Payload{}, fmt.Errorf("encoding payload: %w", err)
	}
	if !bytes.Equal(raw, canonical) {
		return Payload{}, errors.New("payload is not in canonical form")
	}
	if p.Version != version || p.Audience != audience {
		return Payload{}, errors.New("payload is for another version or service")
	}
	if !encodes(p.ID, idBytes) || !encodes(p.TokenHash, sha256.Size) {
		return Payload{}, errors.New("malformed invite ID or token hash")
	}
	return p, p.checkTimes(now)
}

func (p Payload) checkTimes(now time.Time) error {
	if p.CreatedAt <= 0 || p.CreatedAt > now.Add(clockSkew).Unix() {
		return errors.New("creation time is missing or in the future")
	}
	// Compared without subtracting, which could overflow.
	if p.ExpiresAt <= p.CreatedAt || p.ExpiresAt > p.CreatedAt+int64(MaxLifetime/time.Second) {
		return fmt.Errorf("expiry must be within %d days of creation", int(MaxLifetime.Hours()/24))
	}
	return nil
}

func encodes(s string, size int) bool {
	raw, err := encoding.DecodeString(s)
	// The decoder skips newlines, so compare the result as well.
	return err == nil && len(raw) == size && encoding.EncodeToString(raw) == s
}

func randomString(size int) string {
	b := make([]byte, size)
	// Never returns an error; it crashes the program instead.
	_, _ = rand.Read(b)
	return encoding.EncodeToString(b)
}
