package invite_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite/invitetest"
)

var now = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func clock() time.Time { return now }

func newPayload(t *testing.T) (payload invite.Payload, token string) {
	t.Helper()
	token = invite.NewToken()
	hash, err := invite.HashToken(token)
	if err != nil {
		t.Fatal(err)
	}
	return invite.NewPayload(invitetest.RPID, hash, []string{"jellyfin-users"}, now, now.Add(time.Hour)), token
}

func encode(t *testing.T, p invite.Payload) []byte {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func newVerifier(t *testing.T, signers ...invite.Signer) *invite.Verifier {
	t.Helper()
	v, err := invite.NewVerifier(invitetest.Origin, signers, clock)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestVerifyAcceptsTrustedSignature(t *testing.T) {
	main, backup := invitetest.NewKey(t, "main"), invitetest.NewKey(t, "backup")
	v := newVerifier(t, main.Signer("main"), backup.Signer("backup"))
	p, token := newPayload(t)
	got, signer, err := v.Verify(backup.SignPayload(p))
	if err != nil {
		t.Fatal(err)
	}
	if signer != "backup" || got.ID != p.ID {
		t.Errorf("got signer %q and ID %q", signer, got.ID)
	}
	if !got.MatchesToken(token) || got.MatchesToken(invite.NewToken()) || got.MatchesToken("") {
		t.Error("only the invite's own token should match")
	}
}

func TestVerifyRejectsForgedCeremonies(t *testing.T) {
	key := invitetest.NewKey(t, "main")
	v := newVerifier(t, key.Signer("main"))
	p, _ := newPayload(t)
	raw := encode(t, p)
	for name, change := range map[string]func(*invitetest.Ceremony){
		"type":         func(c *invitetest.Ceremony) { c.Type = "webauthn.create" },
		"origin":       func(c *invitetest.Ceremony) { c.Origin = "https://authelia.example.com" },
		"subdomain":    func(c *invitetest.Ceremony) { c.Origin = "https://x.invites.example.com" },
		"http":         func(c *invitetest.Ceremony) { c.Origin = "http://invites.example.com" },
		"RP ID":        func(c *invitetest.Ceremony) { c.RPID = "example.com" },
		"challenge":    func(c *invitetest.Ceremony) { c.Challenge = invite.Challenge([]byte("other")) },
		"raw payload":  func(c *invitetest.Ceremony) { c.Challenge = raw },
		"no touch":     func(c *invitetest.Ceremony) { c.Flags = 0 },
		"cross-origin": func(c *invitetest.Ceremony) { c.CrossOrigin = true },
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := v.Verify(key.Sign(raw, change)); !errors.Is(err, invite.ErrInvalid) {
				t.Errorf("got %v, want ErrInvalid", err)
			}
		})
	}
}

func TestVerifyRejectsChangedPayload(t *testing.T) {
	key := invitetest.NewKey(t, "main")
	v := newVerifier(t, key.Signer("main"))
	p, _ := newPayload(t)
	signed := key.SignPayload(p)
	p.Groups = append(p.Groups, "romm-users")
	signed.Payload = encode(t, p)
	if _, _, err := v.Verify(signed); !errors.Is(err, invite.ErrInvalid) {
		t.Errorf("got %v, want ErrInvalid", err)
	}
}

func TestVerifyRejectsOtherSigners(t *testing.T) {
	trusted := invitetest.NewKey(t, "main")
	p, _ := newPayload(t)
	if _, _, err := newVerifier(t).Verify(trusted.SignPayload(p)); !errors.Is(err, invite.ErrUnknownSigner) {
		t.Errorf("no signers: got %v, want ErrUnknownSigner", err)
	}
	v := newVerifier(t, trusted.Signer("main"))
	if _, _, err := v.Verify(invitetest.NewKey(t, "other").SignPayload(p)); !errors.Is(err, invite.ErrUnknownSigner) {
		t.Errorf("unknown key: got %v, want ErrUnknownSigner", err)
	}
	// Same credential ID, different private key.
	if _, _, err := v.Verify(invitetest.NewKey(t, "main").SignPayload(p)); !errors.Is(err, invite.ErrInvalid) {
		t.Errorf("copied credential ID: got %v, want ErrInvalid", err)
	}
}

func TestVerifyRejectsMalformedAssertions(t *testing.T) {
	v := newVerifier(t, invitetest.NewKey(t, "main").Signer("main"))
	p, _ := newPayload(t)
	for _, assertion := range []string{``, `null`, `{}`, `[]`, `{"id":"bWFpbg","rawId":"bWFpbg","type":"public-key"}`} {
		_, _, err := v.Verify(invite.Signed{Payload: encode(t, p), Assertion: json.RawMessage(assertion)})
		if !errors.Is(err, invite.ErrInvalid) {
			t.Errorf("%q: got %v, want ErrInvalid", assertion, err)
		}
	}
}

func TestParsePayloadRequiresCanonicalForm(t *testing.T) {
	p, _ := newPayload(t)
	raw := string(encode(t, p))
	for name, changed := range map[string]string{
		"unknown field":   strings.Replace(raw, `{`, `{"admin":true,`, 1),
		"duplicate field": strings.Replace(raw, `"groups":`, `"groups":["full-admin"],"groups":`, 1),
		"field case":      strings.Replace(raw, `"groups"`, `"Groups"`, 1),
		"whitespace":      raw + "\n",
		"trailing data":   raw + raw,
		"empty":           "",
		"null":            "null",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := invite.ParsePayload([]byte(changed), invitetest.RPID, now); err == nil {
				t.Errorf("accepted %s", changed)
			}
		})
	}
}

func TestParsePayloadRejectsBadValues(t *testing.T) {
	for name, change := range map[string]func(*invite.Payload){
		"version":         func(p *invite.Payload) { p.Version = 2 },
		"audience":        func(p *invite.Payload) { p.Audience = "other.example.com" },
		"empty ID":        func(p *invite.Payload) { p.ID = "" },
		"ID newline":      func(p *invite.Payload) { p.ID += "\n" },
		"short hash":      func(p *invite.Payload) { p.TokenHash = p.ID },
		"no creation":     func(p *invite.Payload) { p.CreatedAt = 0 },
		"future creation": func(p *invite.Payload) { p.CreatedAt = now.Add(time.Hour).Unix() },
		"backwards":       func(p *invite.Payload) { p.ExpiresAt = p.CreatedAt },
		"too long":        func(p *invite.Payload) { p.ExpiresAt = p.CreatedAt + int64(invite.MaxLifetime.Seconds()) + 1 },
		"overflow":        func(p *invite.Payload) { p.CreatedAt, p.ExpiresAt = -1<<63, 1<<63-1 },
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := newPayload(t)
			change(&p)
			if _, err := invite.ParsePayload(encode(t, p), invitetest.RPID, now); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestVerifyAllowsExpiredInvites(t *testing.T) {
	key := invitetest.NewKey(t, "main")
	v := newVerifier(t, key.Signer("main"))
	p, _ := newPayload(t)
	p.CreatedAt, p.ExpiresAt = now.Add(-2*time.Hour).Unix(), now.Unix()
	got, _, err := v.Verify(key.SignPayload(p))
	if err != nil {
		t.Fatalf("expired invites must verify, so they can be deleted: %v", err)
	}
	if !got.Expired(now) || got.Expired(now.Add(-time.Second)) {
		t.Error("an invite expires exactly at expiresAt")
	}
}

func TestNewVerifierRejectsBadConfig(t *testing.T) {
	good := invitetest.NewKey(t, "main").Signer("main")
	// An EdDSA key: {1: 1, 3: -8, -1: 6, -2: 32 bytes}.
	edDSA := invite.Signer{Name: "ed", CredentialID: "ZWQ", PublicKey: "pAEBAycgBiFYIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
	for name, signers := range map[string][]invite.Signer{
		"duplicate": {good, good},
		"no name":   {{CredentialID: good.CredentialID, PublicKey: good.PublicKey}},
		"no ID":     {{Name: "x", PublicKey: good.PublicKey}},
		"bad key":   {{Name: "x", CredentialID: good.CredentialID, PublicKey: "AAAA"}},
		"not ES256": {edDSA},
	} {
		if _, err := invite.NewVerifier(invitetest.Origin, signers, clock); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, origin := range []string{"", "invites.example.com", "http://invites.example.com", "https://invites.example.com/"} {
		if _, err := invite.NewVerifier(origin, nil, clock); err == nil {
			t.Errorf("accepted origin %q", origin)
		}
	}
}
