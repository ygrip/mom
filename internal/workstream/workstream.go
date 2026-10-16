// Package workstream provides centralized session continuity per
// MOM_IMPLEMENTATION_PLAN_v2.md §22 (Workstream State) and §54 (Workstreams
// as Shared Cross-Session State), backed by the `workstreams` table from
// internal/db/migrations/0009_workstreams.sql (bd task mom-7gy.8).
//
// A workstream is a central mom entity, not a repository file: nothing is
// ever written into the repository being worked on (no ACTIVE.md or
// equivalent). Instead, a workstream is looked up by (project_id, branch)
// — see FindActiveByBranch — so multiple sessions/agents working on the
// same goal on the same branch (e.g. a Claude Code session and a Codex
// session) share the same durable state.
package workstream

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Status values for the workstreams.status column.
const (
	StatusActive    = "active"
	StatusCompleted = "completed"
	StatusAbandoned = "abandoned"
)

// ErrNotFound is returned by Get, Update, and FindActiveByBranch when the
// requested workstream does not exist.
var ErrNotFound = errors.New("workstream: not found")

// Workstream mirrors a row of the `workstreams` table.
type Workstream struct {
	ID           string
	ProjectID    string
	Branch       sql.NullString
	Goal         sql.NullString
	CurrentState sql.NullString
	NextAction   sql.NullString
	Blockers     sql.NullString
	Status       string
	UpdatedAt    time.Time
}

// FormatContext renders w's current-work/next/blocked state as the compact
// three-section block from §22's example automatic-context illustration
// ("Current work: ... Next: ... Blocked: ..."), for injection into the same
// "[MOM]" context block memory retrieval already renders (see
// internal/retrieval.RenderWithWorkstream). Any unset field (CurrentState,
// NextAction, Blockers) prints as "None." rather than being omitted, matching
// §22's own example, which shows "Blocked:\nNone." even when there is
// nothing blocking. w is never nil-checked by design: callers only invoke
// this after a successful Store.FindActiveByBranch, which never returns a
// nil *Workstream on success.
func (w *Workstream) FormatContext() string {
	var b strings.Builder
	b.WriteString("Current work:\n")
	b.WriteString(orNone(w.CurrentState))
	b.WriteString("\n\nNext:\n")
	b.WriteString(orNone(w.NextAction))
	b.WriteString("\n\nBlocked:\n")
	b.WriteString(orNone(w.Blockers))
	return b.String()
}

// orNone returns s's string value, or the literal "None." if s is unset or
// empty.
func orNone(s sql.NullString) string {
	if s.Valid && s.String != "" {
		return s.String
	}
	return "None."
}

// Store provides CRUD and branch-aware lookup access to the `workstreams`
// table, over a *sql.DB opened and migrated via internal/db (db.Open +
// db.Migrate).
type Store struct {
	db *sql.DB
}

// NewStore wraps db in a Store. db is expected to already have the
// workstreams schema applied (see internal/db.Migrate).
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// newWorkstreamID generates a new random id for a workstreams row: 16 bytes
// (128 bits) of crypto/rand entropy, hex-encoded — the same dependency-free
// id pattern used for local project ids (see internal/project/fallback.go's
// newLocalProjectID), rather than pulling in a UUID library.
func newWorkstreamID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("workstream: generate id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// Create inserts w as a new workstreams row. If w.ID is empty, a new id is
// generated (see newWorkstreamID) and written back into w.ID. w.UpdatedAt is
// set to now if it is the zero value.
func (s *Store) Create(ctx context.Context, w *Workstream) error {
	if w.ProjectID == "" {
		return errors.New("workstream: Create: empty project id")
	}
	if w.Status == "" {
		return errors.New("workstream: Create: empty status")
	}

	if w.ID == "" {
		id, err := newWorkstreamID()
		if err != nil {
			return err
		}
		w.ID = id
	}
	if w.UpdatedAt.IsZero() {
		w.UpdatedAt = time.Now().UTC()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO workstreams (
			id, project_id, branch, goal, current_state, next_action, blockers, status, updated_at
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ID, w.ProjectID, w.Branch, w.Goal, w.CurrentState, w.NextAction, w.Blockers, w.Status, w.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("workstream: create %q: %w", w.ID, err)
	}
	return nil
}

// Get fetches the workstream with the given id. It returns an error
// wrapping ErrNotFound if no such workstream exists.
func (s *Store) Get(ctx context.Context, id string) (*Workstream, error) {
	w := &Workstream{}
	err := s.db.QueryRowContext(ctx, `
		SELECT id, project_id, branch, goal, current_state, next_action, blockers, status, updated_at
		FROM workstreams WHERE id = ?`, id,
	).Scan(
		&w.ID, &w.ProjectID, &w.Branch, &w.Goal, &w.CurrentState, &w.NextAction, &w.Blockers, &w.Status, &w.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("workstream: get %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("workstream: get %q: %w", id, err)
	}
	return w, nil
}

// Update writes w's mutable fields (goal, current_state, next_action,
// blockers, status) to the workstreams row identified by w.ID, and bumps
// updated_at to now. It returns an error wrapping ErrNotFound if no
// workstream with w.ID exists. id, project_id, and branch are not mutated
// here — a workstream's identity and branch scoping are fixed at Create
// time.
func (s *Store) Update(ctx context.Context, w *Workstream) error {
	if w.ID == "" {
		return errors.New("workstream: Update: empty id")
	}

	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE workstreams
		SET goal = ?, current_state = ?, next_action = ?, blockers = ?, status = ?, updated_at = ?
		WHERE id = ?`,
		w.Goal, w.CurrentState, w.NextAction, w.Blockers, w.Status, now, w.ID,
	)
	if err != nil {
		return fmt.Errorf("workstream: update %q: %w", w.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("workstream: update %q: rows affected: %w", w.ID, err)
	}
	if n == 0 {
		return fmt.Errorf("workstream: update %q: %w", w.ID, ErrNotFound)
	}
	w.UpdatedAt = now
	return nil
}

// FindActiveByBranch is the branch-aware lookup from §22: given projectID
// and branch, it returns the workstream with status = "active" for that
// (project_id, branch) pair. It returns an error wrapping ErrNotFound if no
// such workstream exists — a normal/expected state (e.g. no work in
// progress on this branch yet) that callers should check for with
// errors.Is, not treat as a hard failure.
func (s *Store) FindActiveByBranch(ctx context.Context, projectID, branch string) (*Workstream, error) {
	w := &Workstream{}
	err := s.db.QueryRowContext(ctx, `
		SELECT id, project_id, branch, goal, current_state, next_action, blockers, status, updated_at
		FROM workstreams
		WHERE project_id = ? AND branch = ? AND status = ?`,
		projectID, branch, StatusActive,
	).Scan(
		&w.ID, &w.ProjectID, &w.Branch, &w.Goal, &w.CurrentState, &w.NextAction, &w.Blockers, &w.Status, &w.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("workstream: find active by branch (project=%q, branch=%q): %w", projectID, branch, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("workstream: find active by branch (project=%q, branch=%q): %w", projectID, branch, err)
	}
	return w, nil
}

// FindLatestByBranch returns the most recently updated workstream (any
// status) for (projectID, branch), or ErrNotFound if none exists. Unlike
// FindActiveByBranch, it is not filtered to status="active" -- callers use
// it to look at what a branch's last completed/abandoned workstream said,
// not to find one to hand off.
func (s *Store) FindLatestByBranch(ctx context.Context, projectID, branch string) (*Workstream, error) {
	w := &Workstream{}
	err := s.db.QueryRowContext(ctx, `
		SELECT id, project_id, branch, goal, current_state, next_action, blockers, status, updated_at
		FROM workstreams
		WHERE project_id = ? AND branch = ?
		ORDER BY updated_at DESC LIMIT 1`,
		projectID, branch,
	).Scan(
		&w.ID, &w.ProjectID, &w.Branch, &w.Goal, &w.CurrentState, &w.NextAction, &w.Blockers, &w.Status, &w.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("workstream: find latest by branch (project=%q, branch=%q): %w", projectID, branch, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("workstream: find latest by branch (project=%q, branch=%q): %w", projectID, branch, err)
	}
	return w, nil
}

// List returns every workstream (any status) for projectID, ordered by
// updated_at descending (most recently touched first). It returns an empty,
// non-nil slice (never an error) when projectID has no workstreams.
func (s *Store) List(ctx context.Context, projectID string) ([]*Workstream, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, project_id, branch, goal, current_state, next_action, blockers, status, updated_at
		FROM workstreams
		WHERE project_id = ?
		ORDER BY updated_at DESC`, projectID,
	)
	if err != nil {
		return nil, fmt.Errorf("workstream: list %q: %w", projectID, err)
	}
	defer rows.Close()

	results := []*Workstream{}
	for rows.Next() {
		w := &Workstream{}
		if err := rows.Scan(
			&w.ID, &w.ProjectID, &w.Branch, &w.Goal, &w.CurrentState, &w.NextAction, &w.Blockers, &w.Status, &w.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("workstream: list %q: scan row: %w", projectID, err)
		}
		results = append(results, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("workstream: list %q: read rows: %w", projectID, err)
	}

	return results, nil
}
