// Package api defines what the web service and the provisioner send each
// other.
package api

import "git.msng.to/teekennedy/k8s-homelab/invites/invite"

// Error codes.
const (
	CodeInvalidInvite = "invalid_invite"
	CodeUnknownSigner = "unknown_signer"
	CodeExpired       = "expired"
	CodeRevoked       = "revoked"
	CodeRedeemed      = "redeemed"
	CodeInProgress    = "in_progress"
	CodeInvalidField  = "invalid_field"
	CodeRateLimited   = "rate_limited"
	CodeUnavailable   = "unavailable"
)

// Error is the body of every failed response.
type Error struct {
	Code string `json:"code"`
	// Field is the invitee's field at fault, if Code is CodeInvalidField.
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	return e.Code + ": " + e.Message
}

// Config tells the web service what invites can contain.
type Config struct {
	Groups             []invite.Group `json:"groups"`
	Signers            []Signer       `json:"signers"`
	MaxLifetimeSeconds int64          `json:"maxLifetimeSeconds"`
}

// Signer identifies a key that can sign invites.
type Signer struct {
	Name         string `json:"name"`
	CredentialID string `json:"credentialId"`
}

// RevokeStatus says why an invite can no longer be used.
type RevokeStatus string

// Revoke results.
const (
	Revoked       RevokeStatus = "revoked"
	Expired       RevokeStatus = "expired"
	Redeemed      RevokeStatus = "redeemed"
	SignerRemoved RevokeStatus = "signer_removed"
)

// RevokeResponse is the result of revoking an invite.
type RevokeResponse struct {
	Status RevokeStatus `json:"status"`
}

// RedeemRequest creates a user from an invite.
type RedeemRequest struct {
	Invite  invite.Signed  `json:"invite"`
	Token   string         `json:"token"`
	Profile invite.Profile `json:"profile"`
}

// RedeemResponse is the user that was created.
type RedeemResponse struct {
	Profile invite.Profile `json:"profile"`
	Groups  []string       `json:"groups"`
}
