// Command jeopardy runs a Jeopardy game night: phones are the buzzers, a TV
// shows the board and the presenters run it from a laptop. See README.md.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/jeopardy/game"
	"git.msng.to/teekennedy/k8s-homelab/jeopardy/server"
	"git.msng.to/teekennedy/k8s-homelab/jeopardy/store"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	dataDir := env("DATA_DIR", "/data")
	maxMB, err := strconv.Atoi(env("MAX_UPLOAD_MB", "500"))
	if err != nil {
		return fmt.Errorf("MAX_UPLOAD_MB: %w", err)
	}
	statePath := filepath.Join(dataDir, "state.json")
	st, err := store.Load(statePath)
	if err != nil {
		return fmt.Errorf("load the game: %w", err)
	}
	g := game.New(st, game.RealClock{}, nil)
	srv, err := server.New(g, server.Config{
		MediaDir:  filepath.Join(dataDir, "media"),
		PublicURL: env("PUBLIC_URL", "http://localhost:8080"),
		MaxUpload: int64(maxMB) << 20,
		WebDir:    os.Getenv("WEB_DIR"),
	}, log)
	if err != nil {
		return fmt.Errorf("start the server: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	saved := make(chan struct{})
	saveCtx, stopSaving := context.WithCancel(context.Background())
	go func() { store.Run(saveCtx, g, statePath, 200*time.Millisecond, log); close(saved) }()

	servers := []*http.Server{
		{Addr: env("LISTEN", ":8080"), Handler: srv.Public(), ReadHeaderTimeout: 10 * time.Second},
		// Only oauth2-proxy can reach this one (NetworkPolicy).
		{Addr: env("ADMIN_LISTEN", ":8081"), Handler: srv.Admin(), ReadHeaderTimeout: 10 * time.Second},
	}
	errs := make(chan error, len(servers))
	for _, s := range servers {
		log.Info("listening", "addr", s.Addr)
		go func() {
			if err := s.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}
	select {
	case <-ctx.Done():
	case err = <-errs:
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, s := range servers {
		// WebSockets are hijacked, so Shutdown doesn't wait for them.
		_ = s.Shutdown(shutdown)
	}
	stopSaving()
	<-saved
	return err
}
