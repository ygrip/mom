// Project registry and client session tracking (bd task mom-bbw.3), backed
// by the `projects` and `sessions` tables from
// internal/db/migrations/0005_projects_sessions.sql, per
// MOM_IMPLEMENTATION_PLAN_v2.md §12.
//
// This is distinct from LocalProjectStore (fallback.go): LocalProjectStore
// resolves the no-remote-configured fallback identity (git_fingerprint ->
// generated local id, per §6.1). ProjectStore here is the general registry
// of every project mom has seen, keyed by the canonical project_key
// (ProjectKey, or a LocalProjectStore id for remote-less repos), updated
// "upsert on sight" every time mom observes activity in a project.
//
// SessionStore tracks client sessions (e.g. a single Claude Code / Codex CLI
// invocation) linked to a project. It implements both the original flat §12
// schema (id, agent, project_id, branch, started_at, ended_at, status) via
// StartSession/EndSession, and the richer §51 client session model
// (harness, model, worktree, workstream, knowledge_revision, last_seen_at)
// added in internal/db/migrations/0006_session_model.sql via
// RegisterSession/Touch (mom-7gy.4 Session registration and client model).
// StartSession remains for simpler/legacy callers (see internal/daemon);
// RegisterSession is the full registration path for new callers.
package project

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrNotFound is returned by GetByKey and GetSession when the requested row
// does not exist.
var ErrNotFound = errors.New("project: not found")

// Session status values written/read by SessionStore.
const (
	SessionStatusActive = "active"
	SessionStatusEnded  = "ended"
)

// Project mirrors a row of the `projects` table.
type Project struct {
	ID           string
	ProjectKey   string
	Organization string
	RemoteURL    string
	FirstSeenAt  time.Time
	LastSeenAt   time.Time
}

// Session mirrors a row of the `sessions` table, including the richer §51
// client session model columns added in
// internal/db/migrations/0006_session_model.sql (mom-7gy.4): Harness,
// Model, Worktree, WorkstreamID, KnowledgeRevision, and LastSeenAt. These
// are all nullable — per §51, mom must never require harness-specific
// state (e.g. a model name) as a precondition for registering a session.
type Session struct {
	ID                string
	Agent             string
	ProjectID         string
	Branch            sql.NullString
	StartedAt         time.Time
	EndedAt           sql.NullTime
	Status            string
	Harness           sql.NullString
	Model             sql.NullString
	Worktree          sql.NullString
	WorkstreamID      sql.NullString
	KnowledgeRevision sql.NullInt64
	LastSeenAt        sql.NullTime
}

// ProjectStore provides upsert-on-sight registry access to the `projects`
// table, over a *sql.DB opened and migrated via internal/db (db.Open +
// db.Migrate).
type ProjectStore struct {
	db *sql.DB
}

// NewProjectStore wraps db in a ProjectStore. db is expected to already have
// the projects/sessions schema applied (see internal/db.Migrate).
func NewProjectStore(db *sql.DB) *ProjectStore {
	return &ProjectStore{db: db}
}

// UpsertSeen records that projectKey was just observed, and returns its
// project id (which is always equal to projectKey — see the id column
// comment in 0005_projects_sessions.sql).
//
// On first sight (no existing row for projectKey), it inserts a new project
// row with first_seen_at = last_seen_at = now. On every later sight, it only
// bumps last_seen_at, leaving first_seen_at untouched; it also refreshes
// organization/remote_url, but only for fields where the new value is
// non-empty and different — a later call with less information (e.g. an
// empty remoteURL) never blanks out a previously recorded value.
//
// This is done with a single INSERT ... ON CONFLICT DO UPDATE statement
// (SQLite upsert syntax) rather than a separate SELECT-then-INSERT/UPDATE,
// so the check-and-write is atomic and race-free under concurrent callers.
func (s *ProjectStore) UpsertSeen(ctx context.Context, projectKey, organization, remoteURL string) (string, error) {
	if projectKey == "" {
		return "", errors.New("project: UpsertSeen: empty project key")
	}

	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO projects (id, project_key, organization, remote_url, first_seen_at, last_seen_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_key) DO UPDATE SET
			last_seen_at = excluded.last_seen_at,
			organization = CASE
				WHEN excluded.organization != '' AND excluded.organization != organization
				THEN excluded.organization ELSE organization END,
			remote_url = CASE
				WHEN excluded.remote_url != '' AND excluded.remote_url != remote_url
				THEN excluded.remote_url ELSE remote_url END`,
		projectKey, projectKey, organization, remoteURL, now, now,
	)
	if err != nil {
		return "", fmt.Errorf("project: upsert seen %q: %w", projectKey, err)
	}

	return projectKey, nil
}

// GetByKey fetches the project with the given project_key. It returns an
// error wrapping ErrNotFound if no such project exists.
func (s *ProjectStore) GetByKey(ctx context.Context, projectKey string) (*Project, error) {
	p := &Project{}
	var organization, remoteURL sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT id, project_key, organization, remote_url, first_seen_at, last_seen_at
		FROM projects WHERE project_key = ?`, projectKey,
	).Scan(&p.ID, &p.ProjectKey, &organization, &remoteURL, &p.FirstSeenAt, &p.LastSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("project: get %q: %w", projectKey, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("project: get %q: %w", projectKey, err)
	}
	p.Organization = organization.String
	p.RemoteURL = remoteURL.String
	return p, nil
}

// SessionStore provides access to the `sessions` table, over a *sql.DB
// opened and migrated via internal/db (db.Open + db.Migrate).
type SessionStore struct {
	db *sql.DB
}

// NewSessionStore wraps db in a SessionStore. db is expected to already have
// the projects/sessions schema applied (see internal/db.Migrate).
func NewSessionStore(db *sql.DB) *SessionStore {
	return &SessionStore{db: db}
}

// StartSession inserts a new session row with the given caller-supplied id,
// linked to projectID and branch, with started_at = now and
// status = SessionStatusActive. branch may be empty, in which case the
// stored branch column is NULL.
func (s *SessionStore) StartSession(ctx context.Context, id, agent, projectID, branch string) error {
	if id == "" {
		return errors.New("project: StartSession: empty session id")
	}

	var branchArg sql.NullString
	if branch != "" {
		branchArg = sql.NullString{String: branch, Valid: true}
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (id, agent, project_id, branch, started_at, ended_at, status)
		VALUES (?, ?, ?, ?, ?, NULL, ?)
		ON CONFLICT (id) DO UPDATE SET
			agent = excluded.agent, project_id = excluded.project_id,
			branch = excluded.branch, ended_at = NULL, status = excluded.status`,
		id, agent, projectID, branchArg, time.Now().UTC(), SessionStatusActive,
	)
	if err != nil {
		return fmt.Errorf("project: start session %q: %w", id, err)
	}
	return nil
}

// EndSession sets ended_at = now and status = SessionStatusEnded for the
// session with the given id. It returns an error wrapping ErrNotFound if no
// session with that id exists.
func (s *SessionStore) EndSession(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET ended_at = ?, status = ? WHERE id = ?`,
		time.Now().UTC(), SessionStatusEnded, id,
	)
	if err != nil {
		return fmt.Errorf("project: end session %q: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("project: end session %q: rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("project: end session %q: %w", id, ErrNotFound)
	}
	return nil
}

// GetSession fetches the session with the given id. It returns an error
// wrapping ErrNotFound if no such session exists.
func (s *SessionStore) GetSession(ctx context.Context, id string) (*Session, error) {
	sess := &Session{}
	err := s.db.QueryRowContext(ctx, `
		SELECT id, agent, project_id, branch, started_at, ended_at, status,
			harness, model, worktree, workstream_id, knowledge_revision, last_seen_at
		FROM sessions WHERE id = ?`, id,
	).Scan(
		&sess.ID, &sess.Agent, &sess.ProjectID, &sess.Branch, &sess.StartedAt, &sess.EndedAt, &sess.Status,
		&sess.Harness, &sess.Model, &sess.Worktree, &sess.WorkstreamID, &sess.KnowledgeRevision, &sess.LastSeenAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("project: get session %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("project: get session %q: %w", id, err)
	}
	return sess, nil
}

// SessionRegistration is the full §51 client session registration payload:
// everything StartSession's narrower, pre-§51 signature does not accept.
// All fields except ID/Agent/ProjectID are optional (empty string = unset,
// stored as NULL) — per the mom-7gy.4 acceptance criteria, no
// harness-specific field (Harness, Model) may be required by the core
// session model, since not every harness/session context exposes them.
type SessionRegistration struct {
	// ID is the caller-supplied session id (e.g. the host agent's own
	// session/conversation id), used as-is rather than generated here.
	ID string
	// Agent is the pre-existing §12 agent/harness identifier (NOT NULL in
	// the schema); kept required for compatibility with StartSession.
	Agent string
	// ProjectID is the project this session is working in (see
	// internal/project.DetectProjectKeyWithFallback).
	ProjectID string
	// Branch is the git branch the session started on, if known.
	Branch string
	// Harness is optional §51 client metadata identifying the harness
	// implementation (e.g. "claude-code", "codex"), distinct from Agent.
	Harness string
	// Model is the optional model identifier reported by the client (e.g.
	// "claude-opus"), if the harness exposes one.
	Model string
	// Worktree is the actual worktree path this session is operating in,
	// distinct from ProjectID: per §50's worktree independence guarantee, a
	// single project can have multiple concurrent worktrees.
	Worktree string
	// WorkstreamID optionally links this session to a workstream. Not
	// validated against a workstreams table, which does not exist yet
	// (mom-7gy.8).
	WorkstreamID string
}

// RegisterSession inserts a new session row from the full §51 registration
// payload, with started_at = last_seen_at = now and
// status = SessionStatusActive. Optional fields left empty in reg are
// stored as NULL, so registering with only ID/Agent/ProjectID set succeeds
// exactly like StartSession — no harness-specific field is required by the
// core session model.
func (s *SessionStore) RegisterSession(ctx context.Context, reg SessionRegistration) error {
	if reg.ID == "" {
		return errors.New("project: RegisterSession: empty session id")
	}

	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (
			id, agent, project_id, branch, started_at, ended_at, status,
			harness, model, worktree, workstream_id, knowledge_revision, last_seen_at
		)
		VALUES (?, ?, ?, ?, ?, NULL, ?, ?, ?, ?, ?, ?, ?)`,
		reg.ID, reg.Agent, reg.ProjectID, nullableString(reg.Branch), now, SessionStatusActive,
		nullableString(reg.Harness), nullableString(reg.Model), nullableString(reg.Worktree),
		nullableString(reg.WorkstreamID), sql.NullInt64{}, now,
	)
	if err != nil {
		return fmt.Errorf("project: register session %q: %w", reg.ID, err)
	}
	return nil
}

// Touch updates only last_seen_at = now for the session with the given id,
// leaving every other column untouched — the "each interaction bumps
// last_seen_at" behavior from §51. It returns an error wrapping ErrNotFound
// if no session with that id exists.
func (s *SessionStore) Touch(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET last_seen_at = ? WHERE id = ?`,
		time.Now().UTC(), id,
	)
	if err != nil {
		return fmt.Errorf("project: touch session %q: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("project: touch session %q: rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("project: touch session %q: %w", id, ErrNotFound)
	}
	return nil
}

// List returns every session (any status) for projectID, ordered by
// started_at descending (most recently started first). It returns an empty,
// non-nil slice (never an error) when projectID has no sessions.
func (s *SessionStore) List(ctx context.Context, projectID string) ([]*Session, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, agent, project_id, branch, started_at, ended_at, status,
			harness, model, worktree, workstream_id, knowledge_revision, last_seen_at
		FROM sessions
		WHERE project_id = ?
		ORDER BY started_at DESC`, projectID,
	)
	if err != nil {
		return nil, fmt.Errorf("project: list sessions %q: %w", projectID, err)
	}
	defer rows.Close()

	results := []*Session{}
	for rows.Next() {
		sess := &Session{}
		if err := rows.Scan(
			&sess.ID, &sess.Agent, &sess.ProjectID, &sess.Branch, &sess.StartedAt, &sess.EndedAt, &sess.Status,
			&sess.Harness, &sess.Model, &sess.Worktree, &sess.WorkstreamID, &sess.KnowledgeRevision, &sess.LastSeenAt,
		); err != nil {
			return nil, fmt.Errorf("project: list sessions %q: scan row: %w", projectID, err)
		}
		results = append(results, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("project: list sessions %q: read rows: %w", projectID, err)
	}

	return results, nil
}

// nullableString converts an empty string to an unset sql.NullString, and
// any other value to a valid one — the convention used throughout
// SessionRegistration's optional fields ("empty = unset").
func nullableString(v string) sql.NullString {
	if v == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: v, Valid: true}
}
