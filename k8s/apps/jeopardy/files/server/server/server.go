// Package server serves the game over HTTP: the pages, uploaded media and the
// WebSockets that carry every change.
//
// It listens twice. The public listener serves contestants and the TV and has
// no presenter routes at all. The admin listener serves the presenter pages
// too, and is only reachable through oauth2-proxy, which sets the identity
// headers it reads.
package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/coder/websocket"
	"rsc.io/qr"

	"git.msng.to/teekennedy/k8s-homelab/jeopardy/game"
	"git.msng.to/teekennedy/k8s-homelab/jeopardy/web"
)

// Config is the server's configuration.
type Config struct {
	MediaDir string
	// Encoded in the join QR code on the TV.
	PublicURL string
	MaxUpload int64
	// Serve the pages from this directory instead of the binary, so edits
	// show on reload. For development.
	WebDir string
}

// Server is the HTTP side of one game.
type Server struct {
	game  *game.Game
	hub   *Hub
	cfg   Config
	log   *slog.Logger
	files fs.FS
	etags map[string]string
}

// New creates the server.
func New(g *game.Game, cfg Config, log *slog.Logger) (*Server, error) {
	if err := os.MkdirAll(cfg.MediaDir, 0o750); err != nil {
		return nil, fmt.Errorf("create media directory: %w", err)
	}
	s := &Server{game: g, hub: NewHub(g, log), cfg: cfg, log: log, files: web.Files, etags: map[string]string{}}
	if cfg.WebDir != "" {
		s.files = os.DirFS(cfg.WebDir)
		return s, nil
	}
	err := fs.WalkDir(web.Files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := web.Files.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		sum := sha256.Sum256(b)
		s.etags[p] = `"` + hex.EncodeToString(sum[:8]) + `"`
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("hash pages: %w", err)
	}
	return s, nil
}

// Hub returns the connection hub.
func (s *Server) Hub() *Hub { return s.hub }

func (s *Server) common(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /{$}", s.page("contestant.html"))
	mux.HandleFunc("GET /tv", s.page("tv.html"))
	mux.HandleFunc("GET /static/", s.static)
	mux.HandleFunc("GET /media/{id}", s.media)
	mux.HandleFunc("GET /join-qr.svg", s.qr)
	mux.HandleFunc("GET /ws", s.contestantWS)
}

// Public is the handler for contestants and the TV.
func (s *Server) Public() http.Handler {
	mux := http.NewServeMux()
	s.common(mux)
	return securityHeaders(mux)
}

// Admin is the handler behind oauth2-proxy: everything Public serves, plus
// the presenters' pages.
func (s *Server) Admin() http.Handler {
	mux := http.NewServeMux()
	s.common(mux)
	mux.HandleFunc("GET /presenter", s.page("presenter.html"))
	mux.HandleFunc("GET /presenter/ws", s.presenterWS)
	mux.HandleFunc("POST /presenter/api/media", s.upload)
	mux.HandleFunc("DELETE /presenter/api/media/{id}", s.deleteMedia)
	mux.HandleFunc("GET /presenter/api/board", s.exportBoard)
	mux.HandleFunc("POST /presenter/api/board", s.importBoard)
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
		h.ServeHTTP(w, r)
	})
}

// presenterName is who oauth2-proxy says signed in.
func presenterName(r *http.Request) string {
	for _, h := range []string{"X-Forwarded-Preferred-Username", "X-Forwarded-User", "X-Forwarded-Email"} {
		if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
			return game.CleanName(v)
		}
	}
	return "presenter"
}

func (s *Server) page(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.serveFile(w, r, name)
	}
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if !strings.HasPrefix(p, "static/") {
		http.NotFound(w, r)
		return
	}
	s.serveFile(w, r, p)
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, p string) {
	b, err := fs.ReadFile(s.files, p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ct := mime.TypeByExtension(path.Ext(p))
	if ct == "" {
		ct = http.DetectContentType(b)
	}
	w.Header().Set("Content-Type", ct)
	// Revalidated on every load, so a new image takes effect at once.
	w.Header().Set("Cache-Control", "no-cache")
	etag, ok := s.etags[p]
	if ok {
		w.Header().Set("ETag", etag)
	}
	if ok && r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(b) //nolint:gosec // G705: the server's own page files.
}

func (s *Server) qr(w http.ResponseWriter, r *http.Request) {
	code, err := qr.Encode(s.cfg.PublicURL, qr.M)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var b bytes.Buffer
	n := code.Size
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="-4 -4 %d %d" shape-rendering="crispEdges"><rect x="-4" y="-4" width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n+8, n+8, n+8, n+8)
	for y := range n {
		for x := range n {
			if code.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x, y)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b.Bytes())
}

// --- WebSockets ------------------------------------------------------------

func (s *Server) contestantWS(w http.ResponseWriter, r *http.Request) {
	role := game.RoleContestant
	if r.URL.Query().Get("role") == "tv" {
		role = game.RoleTV
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	ws.SetReadLimit(256 << 10)
	s.hub.Serve(r.Context(), ws, role, "", s.handleContestant)
}

func (s *Server) presenterWS(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	ws.SetReadLimit(8 << 20)
	s.hub.Serve(r.Context(), ws, game.RolePresenter, presenterName(r), s.handlePresenter)
}

// --- media -------------------------------------------------------------------

func (s *Server) media(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m, ok := s.game.MediaByID(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(filepath.Join(s.cfg.MediaDir, m.ID))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "unreadable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", m.ContentType)
	// IDs are never reused, so a file never changes.
	w.Header().Set("Cache-Control", "private, max-age=604800, immutable")
	// ServeContent answers Range requests, which iOS needs to play video.
	http.ServeContent(w, r, "", st.ModTime(), f)
}

func mediaKind(contentType string) string {
	for _, k := range []string{"image", "video", "audio"} {
		if strings.HasPrefix(contentType, k+"/") {
			return k
		}
	}
	return ""
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUpload)
	mr, err := r.MultipartReader()
	if err != nil {
		jsonError(w, http.StatusBadRequest, "Send the file as multipart/form-data.")
		return
	}
	var uploaded []game.Media
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			jsonError(w, http.StatusBadRequest, uploadErr(err))
			return
		}
		if part.FormName() != "file" || part.FileName() == "" {
			continue
		}
		m, err := s.saveUpload(part)
		if err != nil {
			jsonError(w, http.StatusBadRequest, uploadErr(err))
			return
		}
		if err := s.game.AddMedia(presenterName(r), m); err != nil {
			_ = os.Remove(filepath.Join(s.cfg.MediaDir, m.ID))
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		uploaded = append(uploaded, m)
	}
	if len(uploaded) == 0 {
		jsonError(w, http.StatusBadRequest, "No file was sent.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"media": uploaded})
}

func uploadErr(err error) string {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return fmt.Sprintf("The file is larger than %d MB.", mbe.Limit>>20)
	}
	if text, ok := userMessage(err); ok {
		return text
	}
	return "The upload failed: " + err.Error()
}

var errNotMedia error = userError("Only images, videos and audio files can be uploaded.")

func (s *Server) saveUpload(part io.Reader) (game.Media, error) {
	name := "file"
	if fp, ok := part.(interface{ FileName() string }); ok {
		name = filepath.Base(fp.FileName())
	}
	head := make([]byte, 512)
	n, err := io.ReadFull(part, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return game.Media{}, fmt.Errorf("read upload: %w", err)
	}
	head = head[:n]
	ct, kind := uploadType(name, head)
	if kind == "" {
		return game.Media{}, errNotMedia
	}
	id := game.NewToken()
	size, err := s.writeMedia(id, io.MultiReader(bytes.NewReader(head), part))
	if err != nil {
		return game.Media{}, err
	}
	return game.Media{ID: id, Name: name, Kind: kind, ContentType: ct, Size: size}, nil
}

// uploadType returns a file's content type and media kind, from its name or
// else its first bytes. The kind is empty for anything that isn't media,
// SVG included: it can carry scripts.
func uploadType(name string, head []byte) (ct, kind string) {
	ct = mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if mediaKind(ct) == "" {
		ct = http.DetectContentType(head)
	}
	if i := strings.Index(ct, ";"); i > 0 {
		ct = ct[:i]
	}
	if ct == "image/svg+xml" {
		return ct, ""
	}
	return ct, mediaKind(ct)
}

// writeMedia stores a media file under id, whole or not at all.
func (s *Server) writeMedia(id string, r io.Reader) (int64, error) {
	tmp, err := os.CreateTemp(s.cfg.MediaDir, ".upload-*")
	if err != nil {
		return 0, fmt.Errorf("create upload file: %w", err)
	}
	// Fails harmlessly once the file is renamed.
	defer func() { _ = os.Remove(tmp.Name()) }()
	size, err := io.Copy(tmp, r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, fmt.Errorf("write upload: %w", err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(s.cfg.MediaDir, id)); err != nil {
		return 0, fmt.Errorf("store upload: %w", err)
	}
	return size, nil
}

func (s *Server) deleteMedia(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.game.DeleteMedia(presenterName(r), id); err != nil {
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	_ = os.Remove(filepath.Join(s.cfg.MediaDir, filepath.Base(id)))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) exportBoard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="jeopardy-board.json"`)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(s.game.Board())
}

func (s *Server) importBoard(w http.ResponseWriter, r *http.Request) {
	var doc game.BoardDoc
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&doc); err != nil {
		jsonError(w, http.StatusBadRequest, "That isn't a board file: "+err.Error())
		return
	}
	dropped, err := s.game.SetBoard(presenterName(r), doc)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"droppedMedia": dropped})
}

func jsonError(w http.ResponseWriter, code int, text string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": text})
}
