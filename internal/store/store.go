// Package store is Redline's durable state.
//
// It wraps SQLite in WAL mode (pure Go, modernc.org/sqlite). Three tables:
//
//	investigations  one row per redline run
//	events          append-only event log; (investigation_id, step_id) unique
//	artifacts       blobs keyed by (investigation_id, name); value is JSON or binary
//
// Writes are small and infrequent; reads need to be cheap on resume. The
// orchestrator uses events for idempotency and leasing (see the orch package).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Store holds the opened database.
type Store struct {
	db   *sql.DB
	path string
}

// Open opens or creates a store at path. The directory is created if missing.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	// _pragma hooks are honored by modernc.org/sqlite via URI.
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(on)&_pragma=busy_timeout(5000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the database.
func (s *Store) Close() error { return s.db.Close() }

// DB exposes the underlying handle for advanced tests.
func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS investigations (
  id          TEXT PRIMARY KEY,
  target_json TEXT NOT NULL,
  profile     TEXT NOT NULL,
  seed        INTEGER NOT NULL,
  budget_json TEXT NOT NULL,
  state       TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  lease_holder TEXT,
  lease_expires_at TEXT
);

CREATE TABLE IF NOT EXISTS events (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  investigation_id TEXT NOT NULL,
  step_id         TEXT NOT NULL,
  state           TEXT NOT NULL,
  kind            TEXT NOT NULL,
  at              TEXT NOT NULL,
  details_json    TEXT,
  UNIQUE (investigation_id, step_id, kind),
  FOREIGN KEY (investigation_id) REFERENCES investigations(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_events_inv ON events(investigation_id, id);

CREATE TABLE IF NOT EXISTS artifacts (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  investigation_id TEXT NOT NULL,
  name            TEXT NOT NULL,
  kind            TEXT NOT NULL,
  body            BLOB NOT NULL,
  created_at      TEXT NOT NULL,
  UNIQUE (investigation_id, name),
  FOREIGN KEY (investigation_id) REFERENCES investigations(id) ON DELETE CASCADE
);
`
	_, err := s.db.Exec(schema)
	return err
}

// Investigation row.
type Investigation struct {
	ID             string
	TargetJSON     string
	Profile        string
	Seed           int64
	BudgetJSON     string
	State          string
	CreatedAt      time.Time
	LeaseHolder    string
	LeaseExpiresAt time.Time
}

// CreateInvestigation inserts or no-ops if id already exists.
func (s *Store) CreateInvestigation(ctx context.Context, inv Investigation) error {
	_, err := s.db.ExecContext(ctx, `
INSERT OR IGNORE INTO investigations(id, target_json, profile, seed, budget_json, state, created_at, lease_holder, lease_expires_at)
VALUES(?,?,?,?,?,?,?,?,?)
`, inv.ID, inv.TargetJSON, inv.Profile, inv.Seed, inv.BudgetJSON, inv.State, inv.CreatedAt.UTC().Format(time.RFC3339Nano), inv.LeaseHolder, timeOrEmpty(inv.LeaseExpiresAt))
	return err
}

// GetInvestigation returns the investigation or ErrNotFound.
var ErrNotFound = errors.New("not found")

func (s *Store) GetInvestigation(ctx context.Context, id string) (Investigation, error) {
	var inv Investigation
	var createdAt, leaseExpires string
	err := s.db.QueryRowContext(ctx, `
SELECT id, target_json, profile, seed, budget_json, state, created_at, COALESCE(lease_holder,''), COALESCE(lease_expires_at,'')
FROM investigations WHERE id = ?
`, id).Scan(&inv.ID, &inv.TargetJSON, &inv.Profile, &inv.Seed, &inv.BudgetJSON, &inv.State, &createdAt, &inv.LeaseHolder, &leaseExpires)
	if errors.Is(err, sql.ErrNoRows) {
		return inv, ErrNotFound
	}
	if err != nil {
		return inv, err
	}
	inv.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
	if leaseExpires != "" {
		inv.LeaseExpiresAt, _ = time.Parse(time.RFC3339Nano, leaseExpires)
	}
	return inv, nil
}

// UpdateState changes the investigation's state.
func (s *Store) UpdateState(ctx context.Context, id, state string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE investigations SET state = ? WHERE id = ?`, state, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateBudgetSeed records the investigation's effective budget (JSON of
// types.Budget) and seed once the CLI flags are resolved.
func (s *Store) UpdateBudgetSeed(ctx context.Context, id, budgetJSON string, seed int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE investigations SET budget_json = ?, seed = ? WHERE id = ?`, budgetJSON, seed, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// AcquireLease tries to take or renew the lease for id; fails if another live lease exists.
func (s *Store) AcquireLease(ctx context.Context, id, holder string, ttl time.Duration) (expiresAt time.Time, err error) {
	now := time.Now().UTC()
	expiresAt = now.Add(ttl)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback()
	var curHolder, curExpires string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(lease_holder,''), COALESCE(lease_expires_at,'') FROM investigations WHERE id = ?`, id).Scan(&curHolder, &curExpires)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	if err != nil {
		return time.Time{}, err
	}
	if curHolder != "" && curHolder != holder && curExpires != "" {
		t, _ := time.Parse(time.RFC3339Nano, curExpires)
		if t.After(now) {
			return time.Time{}, fmt.Errorf("lease held by %s until %s", curHolder, t)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE investigations SET lease_holder=?, lease_expires_at=? WHERE id=?`, holder, expiresAt.Format(time.RFC3339Nano), id); err != nil {
		return time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return time.Time{}, err
	}
	return expiresAt, nil
}

// ReleaseLease clears the lease if held by holder.
func (s *Store) ReleaseLease(ctx context.Context, id, holder string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE investigations SET lease_holder=NULL, lease_expires_at=NULL WHERE id=? AND lease_holder=?`, id, holder)
	return err
}

// LogEvent writes an event; returns ErrDuplicate if the (step_id,kind) combo already exists.
var ErrDuplicate = errors.New("duplicate event")

// Event represents one logged step edge.
type Event struct {
	ID              int64
	InvestigationID string
	StepID          string
	State           string
	Kind            string // start | complete | fail | note
	At              time.Time
	Details         map[string]any
}

// LogEvent inserts an event; the uniqueness of (investigation, step, kind) makes
// orchestrator steps idempotent.
func (s *Store) LogEvent(ctx context.Context, e Event) error {
	var det any
	if e.Details == nil {
		det = nil
	} else {
		b, err := json.Marshal(e.Details)
		if err != nil {
			return err
		}
		det = string(b)
	}
	at := e.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO events(investigation_id, step_id, state, kind, at, details_json) VALUES(?,?,?,?,?,?)
`, e.InvestigationID, e.StepID, e.State, e.Kind, at.UTC().Format(time.RFC3339Nano), det)
	if err != nil {
		// modernc sqlite error strings include the UNIQUE constraint msg.
		if isUniqueErr(err) {
			return ErrDuplicate
		}
		return err
	}
	return nil
}

// HasCompletedStep returns true if the step previously logged a "complete".
func (s *Store) HasCompletedStep(ctx context.Context, invID, stepID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM events WHERE investigation_id=? AND step_id=? AND kind='complete'`, invID, stepID).Scan(&n)
	return n > 0, err
}

// ListEvents returns events for an investigation in insertion order.
func (s *Store) ListEvents(ctx context.Context, invID string) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, step_id, state, kind, at, COALESCE(details_json,'') FROM events WHERE investigation_id=? ORDER BY id ASC
`, invID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var at, det string
		if err := rows.Scan(&e.ID, &e.StepID, &e.State, &e.Kind, &at, &det); err != nil {
			return nil, err
		}
		e.InvestigationID = invID
		e.At, _ = time.Parse(time.RFC3339Nano, at)
		if det != "" {
			_ = json.Unmarshal([]byte(det), &e.Details)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PutArtifact stores or replaces an artifact.
func (s *Store) PutArtifact(ctx context.Context, invID, name, kind string, body []byte) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO artifacts(investigation_id, name, kind, body, created_at) VALUES(?,?,?,?,?)
ON CONFLICT(investigation_id, name) DO UPDATE SET body=excluded.body, kind=excluded.kind, created_at=excluded.created_at
`, invID, name, kind, body, now)
	return err
}

// GetArtifact returns the artifact bytes or ErrNotFound.
func (s *Store) GetArtifact(ctx context.Context, invID, name string) ([]byte, string, error) {
	var body []byte
	var kind string
	err := s.db.QueryRowContext(ctx, `SELECT body, kind FROM artifacts WHERE investigation_id=? AND name=?`, invID, name).Scan(&body, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	return body, kind, err
}

func timeOrEmpty(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	// modernc.org/sqlite reports "constraint failed: UNIQUE ..."
	return containsAny(s, "UNIQUE", "constraint failed")
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(sub) == 0 {
			continue
		}
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
	}
	return false
}
