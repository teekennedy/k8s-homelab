// Package store keeps the game state in a JSON file, so a restart mid-game
// loses nothing.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/jeopardy/game"
)

// Load reads the state, or returns nil if there is none yet.
func Load(path string) (*game.State, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the path comes from DATA_DIR.
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	var s game.State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &s, nil
}

// Write replaces the file atomically: a crash leaves the old or the new
// state, never half of one.
func Write(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return fmt.Errorf("create state file: %w", err)
	}
	// Fails harmlessly once the file is renamed.
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(b)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write state: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace state: %w", err)
	}
	return nil
}

// Run saves the state after changes, at most every interval, until ctx ends,
// and then once more.
func Run(ctx context.Context, g *game.Game, path string, interval time.Duration, log *slog.Logger) {
	save := func(force bool) {
		b, ok, err := g.TakeSnapshot(force)
		if err != nil {
			log.Error("encoding state", "err", err)
			return
		}
		if !ok {
			return
		}
		if err := Write(path, b); err != nil {
			log.Error("saving state", "err", err)
		}
	}
	for {
		select {
		case <-ctx.Done():
			save(true)
			return
		case <-g.Changed():
			save(false)
			select {
			case <-ctx.Done():
			case <-time.After(interval):
			}
		}
	}
}
