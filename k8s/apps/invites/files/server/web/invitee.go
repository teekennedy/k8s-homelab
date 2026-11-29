package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
)

// codeLinkUnusable covers every link that doesn't work, so that a response
// doesn't reveal why.
const codeLinkUnusable = "link_unusable"

func linkUnusable() *api.Error {
	return &api.Error{
		Code:    codeLinkUnusable,
		Message: "This invite link doesn't work. It may have expired or been used. Ask for a new one.",
	}
}

// invitePage is the same for every invite. Its script reads the token from the
// URL fragment, which browsers don't send, so it stays out of request logs.
func (s *Server) invitePage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "invite", page{
		Title: "You're invited", Script: "invite.js", Data: struct{ PasswordURL string }{s.PasswordURL},
	})
}

// lookup says whether a link can be used. If it already has been, it returns
// what its owner needs to set their password. Links can be forwarded, so that
// doesn't include their email address.
func (s *Server) lookup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	record, err := s.Store.ByToken(r.Context(), in.Token)
	if err != nil {
		writeError(w, r, hideReason(err))
		return
	}
	err = s.Provisioner.Verify(r.Context(), record.Signed)
	var refused *api.Error
	switch {
	case err == nil:
		writeJSON(w, r, http.StatusOK, struct{}{})
	case !errors.As(err, &refused):
		writeError(w, r, err)
	case refused.Code == api.CodeInProgress:
		// They can finish by entering the same details.
		writeJSON(w, r, http.StatusOK, struct{}{})
	default:
		s.lookupRefused(w, r, record, refused)
	}
}

// lookupRefused responds to a link that the provisioner refused, which may be
// because it was used. If its signer has been removed since, that's the reason
// the provisioner gives instead.
func (s *Server) lookupRefused(w http.ResponseWriter, r *http.Request, record Record, refused *api.Error) {
	accounts, err := s.accounts(r.Context(), record)
	if err != nil {
		writeError(w, r, hideReason(err))
		return
	}
	account, ok := accounts[record.Payload.TokenHash]
	if !ok || account.Removed {
		writeError(w, r, hideReason(refused))
		return
	}
	writeJSON(w, r, http.StatusOK, finished(invite.Profile{Username: account.Username}, account.Groups))
}

// finished is the response for an account that's ready.
func finished(profile invite.Profile, groups []string) map[string]any {
	return map[string]any{
		"profile":  profile,
		"jellyfin": slices.Contains(groups, "jellyfin-users"),
		"seerr":    slices.Contains(groups, "seerr-users"),
	}
}

func (s *Server) accept(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token   string         `json:"token"`
		Profile invite.Profile `json:"profile"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	record, err := s.Store.ByToken(r.Context(), in.Token)
	if err != nil {
		writeError(w, r, hideReason(err))
		return
	}
	// Closing the tab mustn't stop us recording the result.
	ctx := context.WithoutCancel(r.Context())
	out, err := s.Provisioner.Redeem(ctx, api.RedeemRequest{
		Invite: record.Signed, Token: in.Token, Profile: in.Profile,
	})
	if err != nil {
		writeError(w, r, hideReason(err))
		return
	}
	if err := s.Store.SetUsername(ctx, record.Key, out.Profile.Username); err != nil {
		// The account exists, and the provisioner won't let the link be reused.
		slog.ErrorContext(ctx, "recording that an invite was used", "error", err)
	}
	writeJSON(w, r, http.StatusOK, finished(out.Profile, out.Groups))
}

// hideReason replaces the errors that say why a link doesn't work.
func hideReason(err error) error {
	if errors.Is(err, errNotFound) {
		return linkUnusable()
	}
	var apiErr *api.Error
	if !errors.As(err, &apiErr) {
		return err
	}
	switch apiErr.Code {
	case api.CodeInvalidField, api.CodeInProgress, api.CodeRateLimited, api.CodeUnavailable:
		return apiErr
	default:
		return linkUnusable()
	}
}
