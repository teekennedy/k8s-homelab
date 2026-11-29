// Package web is the public invite service: pages for invitees, and for admins
// to manage invites. It can't create users or sign invites. It only passes
// signed invites to the provisioner, which doesn't trust it.
package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
	"git.msng.to/teekennedy/k8s-homelab/invites/ratelimit"
)

const (
	maxRequest = 32 << 10
	maxClients = 10_000

	contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; " +
		"connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
)

//go:embed templates static
var assets embed.FS

// Provisioner is the internal service that checks and redeems invites.
type Provisioner interface {
	Config(ctx context.Context) (api.Config, error)
	Verify(ctx context.Context, signed invite.Signed) error
	Revoke(ctx context.Context, signed invite.Signed) (api.RevokeStatus, error)
	Redeem(ctx context.Context, req api.RedeemRequest) (api.RedeemResponse, error)
	Accounts(ctx context.Context, tokens []string) (map[string]api.Account, error)
}

// Options configure a Server.
type Options struct {
	// Origin is this service's origin, e.g. https://invites.example.com.
	Origin string
	// PasswordURL is where new users set their password.
	PasswordURL string
	Auth        AuthConfig
	Store       *Store
	Provisioner Provisioner
	Now         func() time.Time
}

// Server serves the public and admin pages.
type Server struct {
	Options
	rpID    string
	auth    *auth
	drafts  *expiring[draft]
	limiter *ratelimit.Limiter
	pages   map[string]*template.Template
}

// New returns a Server.
func New(o Options) (*Server, error) {
	rpID, err := invite.RPID(o.Origin)
	if err != nil {
		return nil, fmt.Errorf("checking origin: %w", err)
	}
	o.Auth.RedirectURL = o.Origin + "/admin/callback"
	s := &Server{
		Options: o,
		rpID:    rpID,
		auth:    newAuth(o.Auth, o.Now),
		drafts:  newExpiring[draft](loginLifetime, o.Now),
		limiter: ratelimit.New(3*time.Second, 20, maxClients, o.Now),
		pages:   map[string]*template.Template{},
	}
	for _, page := range []string{"invite", "list", "edit", "keys", "message"} {
		s.pages[page], err = template.ParseFS(assets, "templates/layout.html", "templates/"+page+".html")
		if err != nil {
			return nil, fmt.Errorf("parsing templates: %w", err)
		}
	}
	return s, nil
}

// Handler serves every route.
func (s *Server) Handler() (http.Handler, error) {
	static, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, fmt.Errorf("finding static files: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.Handle("GET /{$}", http.RedirectHandler("/admin", http.StatusFound))

	mux.HandleFunc("GET /invite", s.invitePage)
	mux.HandleFunc("POST /api/invite/lookup", s.limited(s.lookup))
	mux.HandleFunc("POST /api/invite/accept", s.limited(s.accept))

	mux.HandleFunc("GET /admin/login", s.limited(s.login))
	mux.HandleFunc("GET /admin/callback", s.limited(s.callback))
	mux.HandleFunc("POST /admin/logout", s.logout)
	mux.HandleFunc("GET /admin", s.adminPage(s.listPage))
	mux.HandleFunc("GET /admin/new", s.adminPage(s.newPage))
	mux.HandleFunc("GET /admin/invites/{key}", s.adminPage(s.editPage))
	mux.HandleFunc("GET /admin/keys", s.adminPage(s.keysPage))
	mux.HandleFunc("POST /admin/api/drafts", s.adminAPI(s.createDraft))
	mux.HandleFunc("POST /admin/api/drafts/{id}/sign", s.adminAPI(s.signDraft))
	mux.HandleFunc("POST /admin/api/invites/{key}/label", s.adminAPI(s.setLabel))
	mux.HandleFunc("POST /admin/api/invites/{key}/delete", s.adminAPI(s.deleteInvite))
	mux.HandleFunc("POST /admin/api/keys", s.adminAPI(s.describeKey))
	return secure(http.NewCrossOriginProtection().Handler(mux)), nil
}

func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/static/") {
			// They have no version in their names, so check for updates.
			h.Set("Cache-Control", "no-cache")
		} else {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// limited limits how often each client can call a public handler.
func (s *Server) limited(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.limiter.Allow(clientIP(r)) {
			writeError(w, r, &api.Error{
				Code: api.CodeRateLimited, Message: "Too many attempts. Wait a minute, then try again.",
			})
			return
		}
		next(w, r)
	}
}

// clientIP returns the address that Traefik saw. Traefik adds it to the end of
// X-Forwarded-For, after anything the client sent. The NetworkPolicy makes
// sure that requests come through Traefik.
func clientIP(r *http.Request) string {
	if values := r.Header.Values("X-Forwarded-For"); len(values) > 0 {
		last := values[len(values)-1]
		return strings.TrimSpace(last[strings.LastIndex(last, ",")+1:])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// page is the data that every template gets.
type page struct {
	Title string
	// Script is the page's script in /static, if it has one.
	Script string
	// Admin is the signed-in admin's username, if any.
	Admin string
	Data  any
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name string, p page) {
	var out bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&out, "layout", p); err != nil {
		slog.ErrorContext(r.Context(), "rendering page", "page", name, "error", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := out.WriteTo(w); err != nil {
		slog.WarnContext(r.Context(), "writing page", "error", err)
	}
}

type message struct {
	Text, Link, LinkText string
}

func readJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest))
	dec.DisallowUnknownFields()
	err := dec.Decode(out)
	if err == nil {
		if _, tokenErr := dec.Token(); !errors.Is(tokenErr, io.EOF) {
			err = errors.New("unexpected data after the request")
		}
	}
	if err != nil {
		// The error isn't logged: it can quote the request, which can hold a
		// token.
		writeError(w, r, badRequest("The request isn't valid. Reload the page, then try again."))
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.WarnContext(r.Context(), "writing response", "error", err)
	}
}

func badRequest(text string) *api.Error {
	return &api.Error{Code: "bad_request", Message: text}
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *api.Error
	switch {
	case errors.Is(err, errNotFound):
		apiErr = &api.Error{
			Code: "not_found", Message: "This invite was changed or deleted. Reload the page, then try again.",
		}
	case !errors.As(err, &apiErr):
		slog.ErrorContext(r.Context(), "request failed", "path", r.URL.Path, "error", err)
		apiErr = &api.Error{Code: api.CodeUnavailable, Message: "The server couldn't finish that. Try again in a minute."}
	}
	status := http.StatusBadRequest
	switch apiErr.Code {
	case api.CodeUnavailable:
		status = http.StatusServiceUnavailable
	case api.CodeRateLimited:
		status = http.StatusTooManyRequests
	}
	writeJSON(w, r, status, apiErr)
}
