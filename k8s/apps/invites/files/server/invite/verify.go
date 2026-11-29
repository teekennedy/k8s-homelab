package invite

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
)

var (
	// ErrUnknownSigner means the signing key isn't trusted, or no longer is.
	ErrUnknownSigner = errors.New("invite was signed by an unknown key")
	// ErrInvalid means the invite is malformed or its signature is wrong.
	ErrInvalid = errors.New("invalid invite")
)

// coseP256 is the COSE identifier for the P-256 curve.
const coseP256 = 1

// Signer is a security key that can sign invites.
type Signer struct {
	Name string `json:"name"`
	// CredentialID is the WebAuthn credential ID in unpadded base64url.
	CredentialID string `json:"credentialId"`
	// PublicKey is the COSE public key in unpadded base64url.
	PublicKey string `json:"publicKey"`
}

// Verifier checks invite signatures.
type Verifier struct {
	origin string
	rpID   string
	// signers is keyed by raw credential ID.
	signers map[string]trustedKey
	now     func() time.Time
}

type trustedKey struct {
	name      string
	publicKey []byte
}

// NewVerifier trusts signers for invites signed on origin. The origin's
// hostname is both the WebAuthn RP ID and the payload audience.
func NewVerifier(origin string, signers []Signer, now func() time.Time) (*Verifier, error) {
	rpID, err := RPID(origin)
	if err != nil {
		return nil, err
	}
	v := &Verifier{origin: origin, rpID: rpID, signers: map[string]trustedKey{}, now: now}
	for _, s := range signers {
		id, err := encoding.DecodeString(s.CredentialID)
		if err != nil || len(id) == 0 || s.Name == "" {
			return nil, fmt.Errorf("signer %q: needs a name and a base64url credential ID", s.Name)
		}
		key, err := encoding.DecodeString(s.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("signer %q: public key is not base64url", s.Name)
		}
		if err := CheckPublicKey(key); err != nil {
			return nil, fmt.Errorf("signer %q: %w", s.Name, err)
		}
		if _, ok := v.signers[string(id)]; ok {
			return nil, fmt.Errorf("signer %q: duplicate credential ID", s.Name)
		}
		v.signers[string(id)] = trustedKey{name: s.Name, publicKey: key}
	}
	return v, nil
}

// RPID returns the WebAuthn RP ID for an origin.
func RPID(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil {
		return "", fmt.Errorf("parsing origin: %w", err)
	}
	local := u.Scheme == "http" && u.Hostname() == "localhost"
	if u.Hostname() == "" || (u.Scheme != "https" && !local) || origin != u.Scheme+"://"+u.Host {
		return "", fmt.Errorf("origin %q must look like https://host", origin)
	}
	return u.Hostname(), nil
}

// CheckPublicKey accepts only ES256 keys on P-256.
func CheckPublicKey(cose []byte) error {
	parsed, err := webauthncose.ParsePublicKey(cose)
	if err != nil {
		return fmt.Errorf("parsing public key: %w", err)
	}
	key, ok := parsed.(webauthncose.EC2PublicKeyData)
	if !ok || key.Algorithm != int64(webauthncose.AlgES256) || key.Curve != coseP256 {
		return errors.New("public key must be ES256 on P-256")
	}
	return nil
}

// Verify checks that a trusted key signed the invite, and returns the payload
// and the signer's name. It accepts expired invites and groups that are no
// longer allowed, so that those invites can still be revoked.
func (v *Verifier) Verify(s Signed) (Payload, string, error) {
	p, err := ParsePayload(s.Payload, v.rpID, v.now())
	if err != nil {
		return Payload{}, "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	assertion, err := protocol.ParseCredentialRequestResponseBytes(s.Assertion)
	if err != nil {
		return Payload{}, "", fmt.Errorf("%w: parsing assertion: %w", ErrInvalid, err)
	}
	key, ok := v.signers[string(assertion.RawID)]
	if !ok {
		return Payload{}, "", ErrUnknownSigner
	}
	err = assertion.Verify(
		encoding.EncodeToString(Challenge(s.Payload)),
		v.rpID,
		"", // No legacy U2F AppID.
		[]string{v.origin}, nil, nil,
		protocol.TopOriginExplicitVerificationMode,
		false, // Not in a cross-origin frame.
		false, // A PIN is not required,
		true,  // but a touch is.
		key.publicKey,
		protocol.SignaturePolicy{},
	)
	if err != nil {
		return Payload{}, "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return p, key.name, nil
}

// MatchesToken reports whether token is the one the invite was made for.
func (p Payload) MatchesToken(token string) bool {
	hash, err := HashToken(token)
	return err == nil && subtle.ConstantTimeCompare([]byte(hash), []byte(p.TokenHash)) == 1
}
