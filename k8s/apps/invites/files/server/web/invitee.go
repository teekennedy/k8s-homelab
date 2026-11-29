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

func (s *Server) lookup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	record, err := s.Store.ByToken(r.Context(), in.Token)
	if err == nil {
		err = s.Provisioner.Verify(r.Context(), record.Signed)
	}
	var apiErr *api.Error
	if errors.As(err, &apiErr) && apiErr.Code == api.CodeInProgress {
		err = nil // They can finish by entering the same details.
	}
	if err != nil {
		writeError(w, r, hideReason(err))
		return
	}
	writeJSON(w, r, http.StatusOK, struct{}{})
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
	writeJSON(w, r, http.StatusOK, map[string]any{
		"profile":  out.Profile,
		"jellyfin": slices.Contains(out.Groups, "jellyfin-users"),
		"seerr":    slices.Contains(out.Groups, "seerr-users"),
	})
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
