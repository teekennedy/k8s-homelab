package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
	"github.com/go-webauthn/webauthn/protocol"
)

const maxLabel = 100

// draft is an invite waiting to be signed. The exact bytes to sign stay here,
// so the browser can't send back different ones.
type draft struct {
	admin   string
	label   string
	token   string
	payload []byte
	// old is the invite being edited, if any.
	old *Record
}

type adminHandler func(w http.ResponseWriter, r *http.Request, admin string)

func (s *Server) adminPage(next adminHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.auth.session(r)
		if !ok {
			http.Redirect(w, r, "/admin/login", http.StatusFound)
			return
		}
		next(w, r, session.username)
	}
}

func (s *Server) adminAPI(next adminHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.auth.session(r)
		if !ok {
			writeJSON(w, r, http.StatusUnauthorized, &api.Error{
				Code: "signed_out", Message: "Your session has ended. Reload the page to sign in again.",
			})
			return
		}
		next(w, r, session.username)
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.start(w, r); err != nil {
		slog.ErrorContext(r.Context(), "starting sign-in", "error", err)
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Sign-in isn't available", message{
			"The sign-in service didn't respond. Try again in a minute.", "/admin/login", "Try again",
		})
	}
}

func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	err := s.auth.finish(w, r)
	switch {
	case err == nil:
		http.Redirect(w, r, "/admin", http.StatusFound)
	case errors.Is(err, errNotAdmin):
		s.renderMessage(w, r, http.StatusForbidden, "You can't manage invites", message{
			Text: "Your account isn't in a group that can manage invites.",
		})
	default:
		slog.WarnContext(r.Context(), "sign-in failed", "error", err)
		s.renderMessage(w, r, http.StatusBadRequest, "Sign-in didn't finish", message{
			"The sign-in expired or was interrupted.", "/admin/login", "Sign in again",
		})
	}
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.auth.signOut(w, r)
	s.renderMessage(w, r, http.StatusOK, "You're signed out", message{
		"You're still signed in to Authelia.", "/admin/login", "Sign in again",
	})
}

func (s *Server) renderMessage(w http.ResponseWriter, r *http.Request, status int, title string, m message) {
	s.render(w, r, status, "message", page{Title: title, Data: m})
}

func (s *Server) renderUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "loading page", "path", r.URL.Path, "error", err)
	s.renderMessage(w, r, http.StatusServiceUnavailable, "This page didn't load", message{
		"The invite service couldn't load its data. Try again in a minute.", r.URL.Path, "Try again",
	})
}

type inviteRow struct {
	Record
	Link    string
	Status  string
	Expires time.Time
}

func (s *Server) row(r Record) inviteRow {
	status := "Ready"
	switch {
	case r.Username != "":
		status = "Used"
	case r.Payload.Expired(s.Now()):
		status = "Expired"
	}
	return inviteRow{
		Record: r, Link: s.Origin + "/invite#" + r.Token, Status: status,
		Expires: time.Unix(r.Payload.ExpiresAt, 0).UTC(),
	}
}

func (s *Server) listPage(w http.ResponseWriter, r *http.Request, admin string) {
	records, err := s.Store.List(r.Context())
	if err != nil {
		s.renderUnavailable(w, r, err)
		return
	}
	s.refresh(r.Context(), records)
	rows := make([]inviteRow, 0, len(records))
	for _, record := range records {
		rows = append(rows, s.row(record))
	}
	s.render(w, r, http.StatusOK, "list", page{Title: "Invites", Script: "admin.js", Admin: admin, Data: rows})
}

type groupChoice struct {
	invite.Group
	Checked bool
}

type editData struct {
	// Invite is the invite being edited, or nil for a new one.
	Invite  *inviteRow
	Groups  []groupChoice
	HasKeys bool
	MaxDays int64
	RPID    string
}

func (s *Server) newPage(w http.ResponseWriter, r *http.Request, admin string) {
	s.renderEdit(w, r, admin, nil)
}

func (s *Server) editPage(w http.ResponseWriter, r *http.Request, admin string) {
	record, err := s.Store.Get(r.Context(), r.PathValue("key"))
	switch {
	case errors.Is(err, errNotFound):
		s.renderMessage(w, r, http.StatusNotFound, "Invite not found", message{
			"It may have been deleted.", "/admin", "See all invites",
		})
	case err != nil:
		s.renderUnavailable(w, r, err)
	default:
		records := []Record{record}
		s.refresh(r.Context(), records)
		row := s.row(records[0])
		s.renderEdit(w, r, admin, &row)
	}
}

func (s *Server) renderEdit(w http.ResponseWriter, r *http.Request, admin string, row *inviteRow) {
	config, err := s.Provisioner.Config(r.Context())
	if err != nil {
		s.renderUnavailable(w, r, err)
		return
	}
	data := editData{
		Invite: row, HasKeys: len(config.Signers) > 0, MaxDays: config.MaxLifetimeSeconds / 86400, RPID: s.rpID,
	}
	for _, g := range config.Groups {
		checked := row != nil && slices.Contains(row.Payload.Groups, g.Name)
		data.Groups = append(data.Groups, groupChoice{g, checked})
	}
	title := "New invite"
	if row != nil {
		title = "Edit invite"
	}
	s.render(w, r, http.StatusOK, "edit", page{Title: title, Script: "admin.js", Admin: admin, Data: data})
}

func (s *Server) keysPage(w http.ResponseWriter, r *http.Request, admin string) {
	config, err := s.Provisioner.Config(r.Context())
	if err != nil {
		s.renderUnavailable(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "keys", page{
		Title: "Security keys", Script: "admin.js", Admin: admin,
		Data: struct {
			Signers []api.Signer
			RPID    string
		}{config.Signers, s.rpID},
	})
}

// createDraft prepares an invite, or a new version of one, to be signed.
func (s *Server) createDraft(w http.ResponseWriter, r *http.Request, admin string) {
	var in struct {
		Key       string   `json:"key"`
		Label     string   `json:"label"`
		Groups    []string `json:"groups"`
		ExpiresAt int64    `json:"expiresAt"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	config, err := s.Provisioner.Config(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	if err := checkDraft(in.Label, in.Groups, config); err != nil {
		writeError(w, r, err)
		return
	}
	d := draft{admin: admin, label: in.Label, token: invite.NewToken()}
	if in.Key != "" {
		old, err := s.Store.Get(r.Context(), in.Key)
		if err != nil {
			writeError(w, r, err)
			return
		}
		d.old, d.token = &old, old.Token
	}
	if d.payload, err = s.newPayload(d.token, in.Groups, in.ExpiresAt); err != nil {
		writeError(w, r, err)
		return
	}
	id := s.drafts.add(d)
	credentials := make([]string, 0, len(config.Signers))
	for _, signer := range config.Signers {
		credentials = append(credentials, signer.CredentialID)
	}
	// The browser works out the challenge, and shows the invite, from payload.
	writeJSON(w, r, http.StatusOK, map[string]any{"id": id, "payload": d.payload, "credentials": credentials})
}

func checkDraft(label string, groups []string, config api.Config) error {
	if err := checkLabel(label); err != nil {
		return err
	}
	if len(config.Signers) == 0 {
		return badRequest("Add a security key before you create invites.")
	}
	if err := invite.CheckGroups(groups, config.Groups); err != nil {
		return badRequest("Check the groups: " + err.Error() + ".")
	}
	return nil
}

func (s *Server) newPayload(token string, groups []string, expiresAt int64) ([]byte, error) {
	hash, err := invite.HashToken(token)
	if err != nil {
		return nil, fmt.Errorf("hashing token: %w", err)
	}
	now := s.Now()
	payload, err := json.Marshal(invite.NewPayload(s.rpID, hash, groups, now, time.Unix(expiresAt, 0)))
	if err != nil {
		return nil, fmt.Errorf("encoding payload: %w", err)
	}
	if _, err := invite.ParsePayload(payload, s.rpID, now); err != nil {
		return nil, badRequest("Choose an expiry in the future, up to 31 days from now.")
	}
	return payload, nil
}

// signDraft checks a signed draft and saves it.
func (s *Server) signDraft(w http.ResponseWriter, r *http.Request, admin string) {
	var in struct {
		Assertion json.RawMessage `json:"assertion"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	d, ok := s.drafts.take(r.PathValue("id"))
	if !ok || d.admin != admin {
		writeError(w, r, badRequest("This invite took too long to sign. Reload the page, then try again."))
		return
	}
	// Finish even if the browser disconnects.
	ctx := context.WithoutCancel(r.Context())
	signed := invite.Signed{Payload: d.payload, Assertion: in.Assertion}
	if err := s.Provisioner.Verify(ctx, signed); err != nil {
		writeError(w, r, err)
		return
	}
	if err := s.save(ctx, d, signed); err != nil {
		// Nobody can see this invite, so make sure it can't be used.
		if _, revokeErr := s.Provisioner.Revoke(ctx, signed); revokeErr != nil {
			slog.ErrorContext(ctx, "revoking an invite that wasn't saved", "error", revokeErr)
		}
		writeError(w, r, err)
		return
	}
	slog.InfoContext(ctx, "invite signed", "user", admin, "edited", d.old != nil)
	writeJSON(w, r, http.StatusOK, struct{}{})
}

func (s *Server) save(ctx context.Context, d draft, signed invite.Signed) error {
	var p invite.Payload
	if err := json.Unmarshal(signed.Payload, &p); err != nil {
		return fmt.Errorf("decoding payload: %w", err)
	}
	if d.old == nil {
		return s.Store.Create(ctx, Record{
			Key: rand.Text(), Label: d.label, Token: d.token, Signed: signed, Payload: p, CreatedBy: d.admin,
		}, s.Now())
	}
	// Revoke first. If saving then fails, the link stops working, but the old
	// version's groups can't be used.
	status, err := s.Provisioner.Revoke(ctx, d.old.Signed)
	if err != nil {
		return fmt.Errorf("revoking the old version: %w", err)
	}
	switch status {
	case api.Revoked, api.Expired:
	case api.SignerRemoved:
		// The old version would work again if its key were added back.
		return badRequest("The key that signed this invite was removed. Delete this invite and create a new one.")
	default:
		return badRequest("This invite has already been used.")
	}
	if err := s.Store.Replace(ctx, d.old.Key, d.label, d.old.Signed.Payload, signed); err != nil {
		slog.ErrorContext(ctx, "saving an edited invite", "error", err)
		return badRequest("Your changes weren't saved, and the link may have stopped working. " +
			"Delete this invite and create a new one.")
	}
	return nil
}

func (s *Server) setLabel(w http.ResponseWriter, r *http.Request, _ string) {
	var in struct {
		Label string `json:"label"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	err := checkLabel(in.Label)
	if err == nil {
		err = s.Store.SetLabel(r.Context(), r.PathValue("key"), in.Label)
	}
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, struct{}{})
}

func checkLabel(label string) error {
	if strings.TrimSpace(label) == "" || utf8.RuneCountInString(label) > maxLabel {
		return badRequest(fmt.Sprintf("Enter a label of up to %d characters.", maxLabel))
	}
	return nil
}

// deleteInvite deletes an invite once the provisioner confirms that it can't
// be used.
func (s *Server) deleteInvite(w http.ResponseWriter, r *http.Request, admin string) {
	ctx := context.WithoutCancel(r.Context())
	record, err := s.Store.Get(ctx, r.PathValue("key"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	status, err := s.Provisioner.Revoke(ctx, record.Signed)
	if err == nil {
		err = s.Store.Delete(ctx, record.Key, record.Signed.Payload)
	}
	if err != nil {
		writeError(w, r, err)
		return
	}
	slog.InfoContext(ctx, "invite deleted", "user", admin, "status", status)
	writeJSON(w, r, http.StatusOK, struct{}{})
}

// describeKey returns the config that would trust a new key. The key isn't
// trusted until someone commits that config.
func (s *Server) describeKey(w http.ResponseWriter, r *http.Request, _ string) {
	var in struct {
		Name       string          `json:"name"`
		Credential json.RawMessage `json:"credential"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := checkLabel(in.Name); err != nil {
		writeError(w, r, badRequest(fmt.Sprintf("Enter a key name of up to %d characters.", maxLabel)))
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(in.Credential)
	if err != nil {
		slog.WarnContext(r.Context(), "parsing new key", "error", err)
		writeError(w, r, badRequest("The security key's response couldn't be read. Try again."))
		return
	}
	key := parsed.Response.AttestationObject.AuthData.AttData
	if err := invite.CheckPublicKey(key.CredentialPublicKey); err != nil {
		writeError(w, r, badRequest("This key can't be used. It needs to support ES256."))
		return
	}
	name, err := json.Marshal(in.Name) // A JSON string is also valid YAML.
	if err != nil {
		writeError(w, r, fmt.Errorf("encoding name: %w", err))
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]string{"yaml": fmt.Sprintf(
		"- name: %s\n  credentialId: %q\n  publicKey: %q\n", name,
		base64.RawURLEncoding.EncodeToString(key.CredentialID),
		base64.RawURLEncoding.EncodeToString(key.CredentialPublicKey),
	)})
}
