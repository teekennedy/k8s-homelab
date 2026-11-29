package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
	_ "modernc.org/sqlite" // Registers the driver.
)

var errNotFound = errors.New("invite not found")

// Record is an invite and its link. Anyone who can read the database can use
// its unused invites: links have to be stored so that admins can copy them.
type Record struct {
	// Key identifies the invite in the admin pages. Unlike the signed ID, it
	// stays the same when the invite is edited.
	Key       string
	Label     string
	Token     string
	Signed    invite.Signed
	Payload   invite.Payload
	CreatedBy string
	// Username is the account it created, if it has been used.
	Username string
}

// Store keeps invites in SQLite.
type Store struct {
	db *sql.DB
}

const tableSQL = `CREATE TABLE IF NOT EXISTS invites (
	key TEXT PRIMARY KEY,
	label TEXT NOT NULL,
	token TEXT NOT NULL,
	token_hash TEXT NOT NULL UNIQUE,
	payload BLOB NOT NULL,
	assertion BLOB NOT NULL,
	created_by TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	username TEXT NOT NULL DEFAULT ''
) STRICT`

const selectSQL = `SELECT key, label, token, payload, assertion, created_by, username FROM invites `

// OpenStore opens the database, creating it if needed.
func OpenStore(ctx context.Context, path string) (*Store, error) {
	// secure_delete overwrites deleted links in the file.
	pragmas := url.Values{"_pragma": {
		"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(FULL)", "secure_delete(ON)",
	}}
	db, err := sql.Open("sqlite", "file:"+path+"?"+pragmas.Encode())
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, tableSQL); err != nil {
		return nil, errors.Join(fmt.Errorf("creating tables: %w", err), db.Close())
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error {
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("closing database: %w", err)
	}
	return nil
}

// List returns every invite, newest first.
func (s *Store) List(ctx context.Context) (records []Record, err error) {
	rows, err := s.db.QueryContext(ctx, selectSQL+`ORDER BY created_at DESC, key`)
	if err != nil {
		return nil, fmt.Errorf("listing invites: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing invites: %w", err)
	}
	return records, nil
}

// Get returns an invite by key, or errNotFound.
func (s *Store) Get(ctx context.Context, key string) (Record, error) {
	return scan(s.db.QueryRowContext(ctx, selectSQL+`WHERE key = ?`, key))
}

// ByToken returns an invite by its link's token, or errNotFound.
func (s *Store) ByToken(ctx context.Context, token string) (Record, error) {
	hash, err := invite.HashToken(token)
	if err != nil {
		return Record{}, errNotFound
	}
	return scan(s.db.QueryRowContext(ctx, selectSQL+`WHERE token_hash = ?`, hash))
}

// Create adds an invite.
func (s *Store) Create(ctx context.Context, r Record, now time.Time) error {
	return s.exec(
		ctx, `INSERT INTO invites (key, label, token, token_hash, payload, assertion, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Key, r.Label, r.Token, r.Payload.TokenHash, r.Signed.Payload, []byte(r.Signed.Assertion), r.CreatedBy, now.Unix(),
	)
}

// Replace saves a newly signed version of an invite. The caller must have
// revoked the version with oldPayload: if it has been replaced or used since,
// this returns errNotFound.
func (s *Store) Replace(ctx context.Context, key, label string, oldPayload []byte, signed invite.Signed) error {
	return s.exec(
		ctx, `UPDATE invites SET label = ?, payload = ?, assertion = ? WHERE key = ? AND payload = ? AND username = ''`,
		label, signed.Payload, []byte(signed.Assertion), key, oldPayload,
	)
}

// SetLabel changes an invite's private label.
func (s *Store) SetLabel(ctx context.Context, key, label string) error {
	return s.exec(ctx, `UPDATE invites SET label = ? WHERE key = ?`, label, key)
}

// SetUsername records that an invite was used.
func (s *Store) SetUsername(ctx context.Context, key, username string) error {
	return s.exec(ctx, `UPDATE invites SET username = ? WHERE key = ?`, username, key)
}

// Delete removes an invite, if payload is still its current version.
func (s *Store) Delete(ctx context.Context, key string, payload []byte) error {
	return s.exec(ctx, `DELETE FROM invites WHERE key = ? AND payload = ?`, key, payload)
}

func (s *Store) exec(ctx context.Context, query string, args ...any) error {
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("saving invite: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("saving invite: %w", err)
	}
	if changed == 0 {
		return errNotFound
	}
	return nil
}

func scan(row interface{ Scan(dest ...any) error }) (Record, error) {
	var r Record
	var assertion []byte
	err := row.Scan(&r.Key, &r.Label, &r.Token, &r.Signed.Payload, &assertion, &r.CreatedBy, &r.Username)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, errNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("reading invite: %w", err)
	}
	r.Signed.Assertion = assertion
	// The provisioner verifies it. This is only for display.
	if err := json.Unmarshal(r.Signed.Payload, &r.Payload); err != nil {
		return Record{}, fmt.Errorf("decoding invite: %w", err)
	}
	return r, nil
}
