// Package invitetest signs invites the way a browser and security key do.
package invitetest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"testing"

	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
)

const (
	// Origin is where keys sign unless a test changes it.
	Origin = "https://invites.example.com"
	// RPID is Origin's RP ID.
	RPID = "invites.example.com"
)

// Key is a software security key.
type Key struct {
	t       testing.TB
	id      []byte
	private *ecdsa.PrivateKey
}

// Ceremony is what the browser and key report. Tests change it to forge one.
type Ceremony struct {
	Type        string
	Origin      string
	RPID        string
	Challenge   []byte
	Flags       byte
	CrossOrigin bool
}

// NewKey returns a key with the given credential ID.
func NewKey(t testing.TB, id string) *Key {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &Key{t: t, id: []byte(id), private: private}
}

// Signer returns the key's public half.
func (k *Key) Signer(name string) invite.Signer {
	k.t.Helper()
	point, err := k.private.PublicKey.Bytes()
	if err != nil {
		k.t.Fatal(err)
	}
	cose, err := webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: point[1:33], -3: point[33:]})
	if err != nil {
		k.t.Fatal(err)
	}
	return invite.Signer{Name: name, CredentialID: b64(k.id), PublicKey: b64(cose)}
}

// Sign signs a payload. Each change is applied to the ceremony first.
func (k *Key) Sign(payload []byte, changes ...func(*Ceremony)) invite.Signed {
	k.t.Helper()
	c := Ceremony{
		Type:      "webauthn.get",
		Origin:    Origin,
		RPID:      RPID,
		Challenge: invite.Challenge(payload),
		Flags:     0x01, // User present.
	}
	for _, change := range changes {
		change(&c)
	}
	clientData := k.marshal(map[string]any{
		"type": c.Type, "challenge": b64(c.Challenge), "origin": c.Origin, "crossOrigin": c.CrossOrigin,
	})
	rpIDHash := sha256.Sum256([]byte(c.RPID))
	authData := append(rpIDHash[:], c.Flags, 0, 0, 0, 1)
	clientHash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(append([]byte{}, authData...), clientHash[:]...))
	signature, err := ecdsa.SignASN1(rand.Reader, k.private, digest[:])
	if err != nil {
		k.t.Fatal(err)
	}
	return invite.Signed{Payload: payload, Assertion: k.marshal(map[string]any{
		"id": b64(k.id), "rawId": b64(k.id), "type": "public-key",
		"response": map[string]string{
			"clientDataJSON":    b64(clientData),
			"authenticatorData": b64(authData),
			"signature":         b64(signature),
		},
	})}
}

// SignPayload encodes and signs a payload.
func (k *Key) SignPayload(p invite.Payload) invite.Signed {
	k.t.Helper()
	return k.Sign(k.marshal(p))
}

func (k *Key) marshal(v any) []byte {
	k.t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		k.t.Fatal(err)
	}
	return out
}

func b64(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}
