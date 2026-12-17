package store

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/jeopardy/game"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if s, err := Load(path); s != nil || err != nil {
		t.Fatalf("missing file: %v %v", s, err)
	}
	g := game.New(nil, game.NewFakeClock(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		Run(ctx, g, path, 10*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	if _, _, err := g.Join("Ana"); err != nil {
		t.Fatal(err)
	}
	cancel()
	<-done
	s, err := Load(path)
	if err != nil || s == nil {
		t.Fatalf("load: %v", err)
	}
	if len(s.Players) != 1 || s.Players[0].Name != "Ana" {
		t.Fatalf("players %+v", s.Players)
	}
}
