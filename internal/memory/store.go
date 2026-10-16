// store.go implements the Memory CRUD API (mom-bbw.5) on top of the
// `memories`, `memory_tags`, and `memory_evidence` tables created by
// internal/db/migrations/0002_memories.sql, using the struct definitions
// and enum Valid() methods from memory.go.
//
// Update in this file is a plain in-place field update with no lifecycle
// enforcement and no supersession-chain logic — those are separate tasks
// (mom-bbw.6 Lifecycle state machine, mom-bbw.7 Supersession and history
// chain). Because chain manipulation isn't implemented here at all, Update
// cannot rewrite the history of a superseded chain by construction.
package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"mom/internal/db"
	"mom/internal/metrics"
	"mom/internal/project"
)

// ErrNotFound is returned by Get and Update when the requested memory id
// does not exist.
var ErrNotFound = errors.New("memory: not found")

// Store provides CRUD access to the durable memory tables over a *sql.DB
// opened and migrated via internal/db (db.Open + db.Migrate).
type Store struct {
	db *sql.DB
}

// NewStore wraps db in a Store. db is expected to already have the
// memory schema applied (see internal/db.Migrate).
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// Create inserts m as a new memory row, along with any Tags and Evidence
// set on m, all inside a single transaction. It validates m.Type,
// m.Status, and — if set — m.Importance before writing anything, rejecting
// invalid enum values and a blank title or summary with a clear error and
// leaving no row behind.
//
// If m.CreatedAt/m.UpdatedAt are the zero time, Create fills them in with
// the current time (and mirrors that onto m) rather than writing a
// zero-value timestamp.
func (s *Store) Create(ctx context.Context, m *Memory) error {
	if err := s.prepare(ctx, m); err != nil {
		return err
	}

	now := time.Now().UTC()
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	if m.UpdatedAt.IsZero() {
		m.UpdatedAt = now
	}

	return db.RetryBusy(db.BusyRetryBudget, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memory: begin create transaction: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		if err := insertMemoryTx(ctx, tx, m); err != nil {
			return err
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("memory: commit create transaction: %w", err)
		}
		return nil
	})
}

// insertMemoryTx inserts m (plus its Tags and Evidence) within an
// already-open transaction, without validating or beginning/committing
// anything itself. It is the transaction-scoped core of Create, factored
// out so Supersede (supersede.go) can insert a new memory row in the same
// transaction as the old row's status update.
func insertMemoryTx(ctx context.Context, tx *sql.Tx, m *Memory) error {
	// A merge may have completed after prepare. Resolve again inside the
	// write transaction so an in-flight caller cannot recreate the old scope.
	if m.ProjectID.Valid {
		key, err := project.ResolveAlias(ctx, tx, m.ProjectID.String)
		if err != nil {
			return err
		}
		m.ProjectID.String = key
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO memories (
			id, type, status, project_id, organization, component,
			workstream_id, title, summary, body, confidence, importance,
			supersedes_id, created_at, updated_at, last_used_at,
			successful_uses, harmful_uses
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, string(m.Type), string(m.Status), m.ProjectID, m.Organization,
		m.Component, m.WorkstreamID, m.Title, m.Summary, m.Body, m.Confidence,
		m.Importance, m.SupersedesID, m.CreatedAt, m.UpdatedAt, m.LastUsedAt,
		m.SuccessfulUses, m.HarmfulUses,
	)
	if err != nil {
		return fmt.Errorf("memory: insert memory %q: %w", m.ID, err)
	}

	for _, tag := range m.Tags {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO memory_tags (memory_id, tag) VALUES (?, ?)`,
			m.ID, tag,
		); err != nil {
			return fmt.Errorf("memory: insert tag %q for memory %q: %w", tag, m.ID, err)
		}
	}

	for _, ev := range m.Evidence {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO memory_evidence (memory_id, evidence, created_at) VALUES (?, ?, ?)`,
			m.ID, ev, m.CreatedAt,
		); err != nil {
			return fmt.Errorf("memory: insert evidence %q for memory %q: %w", ev, m.ID, err)
		}
	}

	return nil
}

// Get fetches the memory with the given id, along with its tags and
// evidence, populating m.Tags and m.Evidence. It returns an error wrapping
// ErrNotFound if no memory with that id exists.
func (s *Store) Get(ctx context.Context, id string) (*Memory, error) {
	m := &Memory{}
	var typ, status string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, type, status, project_id, organization, component,
			workstream_id, title, summary, body, confidence, importance,
			supersedes_id, created_at, updated_at, last_used_at,
			successful_uses, harmful_uses
		FROM memories WHERE id = ?`, id,
	).Scan(
		&m.ID, &typ, &status, &m.ProjectID, &m.Organization, &m.Component,
		&m.WorkstreamID, &m.Title, &m.Summary, &m.Body, &m.Confidence,
		&m.Importance, &m.SupersedesID, &m.CreatedAt, &m.UpdatedAt,
		&m.LastUsedAt, &m.SuccessfulUses, &m.HarmfulUses,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("memory: get %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("memory: get %q: %w", id, err)
	}
	m.Type = MemoryType(typ)
	m.Status = Status(status)

	tags, err := s.tagsFor(ctx, id)
	if err != nil {
		return nil, err
	}
	m.Tags = tags

	evidence, err := s.evidenceFor(ctx, id)
	if err != nil {
		return nil, err
	}
	m.Evidence = evidence

	return m, nil
}

// tagsFor returns the tags attached to memoryID, in insertion order.
func (s *Store) tagsFor(ctx context.Context, memoryID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT tag FROM memory_tags WHERE memory_id = ? ORDER BY rowid`, memoryID,
	)
	if err != nil {
		return nil, fmt.Errorf("memory: query tags for %q: %w", memoryID, err)
	}
	defer rows.Close()

	var tags []string
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, fmt.Errorf("memory: scan tag for %q: %w", memoryID, err)
		}
		tags = append(tags, tag)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: read tags for %q: %w", memoryID, err)
	}
	return tags, nil
}

// evidenceFor returns the evidence strings attached to memoryID, in
// insertion order.
func (s *Store) evidenceFor(ctx context.Context, memoryID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT evidence FROM memory_evidence WHERE memory_id = ? ORDER BY id`, memoryID,
	)
	if err != nil {
		return nil, fmt.Errorf("memory: query evidence for %q: %w", memoryID, err)
	}
	defer rows.Close()

	var evidence []string
	for rows.Next() {
		var ev string
		if err := rows.Scan(&ev); err != nil {
			return nil, fmt.Errorf("memory: scan evidence for %q: %w", memoryID, err)
		}
		evidence = append(evidence, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: read evidence for %q: %w", memoryID, err)
	}
	return evidence, nil
}

// Update overwrites the mutable fields of an existing memory (title,
// summary, body, status, importance, confidence, workstream_id, component)
// and sets updated_at to the current time. It validates m.Status and, if
// set, m.Importance before writing, and rejects a blank title or summary (a
// memory cannot be emptied after the fact any more than it can be created
// empty). It does not touch id, type, project_id,
// organization, supersedes_id, created_at, last_used_at, or the use
// counters, and it does not modify tags/evidence/relations or the
// supersession chain — see the package doc comment.
//
// If m.Status is verified or active, the write also bumps the global
// knowledge revision (§52), atomically in the same transaction as the
// update — see revision.go's package doc for why only verified/active is
// treated as a "verified-knowledge write" here.
//
// It returns an error wrapping ErrNotFound if no memory with m.ID exists.
func (s *Store) Update(ctx context.Context, m *Memory) error {
	if !m.Status.Valid() {
		return fmt.Errorf("memory: update %q: invalid status %q", m.ID, m.Status)
	}
	if err := validateContent(m.Title, m.Summary); err != nil {
		return fmt.Errorf("memory: update %q: %w", m.ID, err)
	}
	if err := validateImportance(m.Importance); err != nil {
		return fmt.Errorf("memory: update %q: %w", m.ID, err)
	}

	m.UpdatedAt = time.Now().UTC()

	return db.RetryBusy(db.BusyRetryBudget, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memory: update %q: begin transaction: %w", m.ID, err)
		}
		defer func() { _ = tx.Rollback() }()

		res, err := tx.ExecContext(ctx, `
			UPDATE memories SET
				title = ?, summary = ?, body = ?, status = ?, importance = ?,
				confidence = ?, workstream_id = ?, component = ?, updated_at = ?
			WHERE id = ?`,
			m.Title, m.Summary, m.Body, string(m.Status), m.Importance,
			m.Confidence, m.WorkstreamID, m.Component, m.UpdatedAt, m.ID,
		)
		if err != nil {
			return fmt.Errorf("memory: update %q: %w", m.ID, err)
		}

		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("memory: update %q: rows affected: %w", m.ID, err)
		}
		if n == 0 {
			return fmt.Errorf("memory: update %q: %w", m.ID, ErrNotFound)
		}

		if m.Status.AutomaticRetrievalEligible() {
			if err := bumpRevisionTx(ctx, tx); err != nil {
				return fmt.Errorf("memory: update %q: %w", m.ID, err)
			}
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("memory: update %q: commit: %w", m.ID, err)
		}
		return nil
	})
}

// TransitionStatus moves the memory identified by id to status "to",
// enforcing the lifecycle graph in lifecycle.go (mom-bbw.6). It loads the
// memory's current status, rejects the change with a clear error if the
// transition is not legal (leaving the row completely untouched), and
// otherwise persists only the status and updated_at columns — unlike
// Update, it does not touch title/summary/body/importance/confidence/etc.
//
// The current-status read, the status update, and (when applicable) the
// knowledge-revision bump below all happen inside one transaction, so a
// concurrent transition on the same id can't be interleaved between the
// read and the write.
//
// If "to" is verified or active, the write also bumps the global knowledge
// revision (§52), atomically alongside the status change — see revision.go's
// package doc for why entry into verified/active specifically is what
// counts as a "verified-knowledge write" here.
//
// It returns an error wrapping ErrNotFound if no memory with id exists.
func (s *Store) TransitionStatus(ctx context.Context, id string, to Status) error {
	return db.RetryBusy(db.BusyRetryBudget, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memory: transition %q: begin transaction: %w", id, err)
		}
		defer func() { _ = tx.Rollback() }()

		var currentStatus string
		err = tx.QueryRowContext(ctx, `SELECT status FROM memories WHERE id = ?`, id).Scan(&currentStatus)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("memory: transition %q: %w", id, ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("memory: transition %q: look up current status: %w", id, err)
		}

		if err := Transition(Status(currentStatus), to); err != nil {
			return fmt.Errorf("memory: transition %q: %w", id, err)
		}

		res, err := tx.ExecContext(ctx,
			`UPDATE memories SET status = ?, updated_at = ? WHERE id = ?`,
			string(to), time.Now().UTC(), id,
		)
		if err != nil {
			return fmt.Errorf("memory: transition %q: %w", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("memory: transition %q: rows affected: %w", id, err)
		}
		if n == 0 {
			return fmt.Errorf("memory: transition %q: %w", id, ErrNotFound)
		}

		if to.AutomaticRetrievalEligible() {
			if err := bumpRevisionTx(ctx, tx); err != nil {
				return fmt.Errorf("memory: transition %q: %w", id, err)
			}
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("memory: transition %q: commit: %w", id, err)
		}

		// §32's "candidate promotion count" diagnostic: a candidate leaving
		// candidate status for verified/active is a promotion. Recorded
		// best-effort, outside the transaction above (it already committed),
		// since a metrics-write failure must never turn a successful
		// transition into a reported error.
		if Status(currentStatus) == StatusCandidate && (to == StatusVerified || to == StatusActive) {
			_ = metrics.Bump(ctx, s.db, "candidate_promotions", 1)
		}
		return nil
	})
}

// Delete permanently removes the memory identified by id, along with every
// row that references it: memory_tags, memory_evidence, and
// memory_relations all declare `ON DELETE CASCADE` on memory_id (migration
// 0002_memories.sql), and internal/db/migrations/0003_memories_fts.sql's
// triggers keep memories_fts in sync on the same delete. Any other memory
// whose supersedes_id pointed at id has that column SET NULL by the same
// migration's FK clause, rather than being deleted itself — only id's own
// row is removed.
//
// Delete is a deliberate escape hatch outside mom's normal lifecycle: per
// internal/gc's package doc and lifecycle.go, memories are otherwise never
// hard-deleted, only invalidated (InvalidateWithReason) or superseded
// (Supersede), so the append-only audit trail those two preserve stays
// intact for every ordinary correction. Delete exists for the remaining
// case neither covers — a memory that should never have existed at all
// (e.g. created against the wrong project, or pure garbage) — not for
// retiring knowledge that used to hold. Callers exposing this (cmd/mom's
// `mom delete`, internal/mcp's mom_delete) are expected to gate it behind
// an explicit, irreversible-action confirmation of their own; Delete itself
// performs no such check.
//
// It returns an error wrapping ErrNotFound if no memory with id exists.
func (s *Store) Delete(ctx context.Context, id string) error {
	return db.RetryBusy(db.BusyRetryBudget, func() error {
		res, err := s.db.ExecContext(ctx, `DELETE FROM memories WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("memory: delete %q: %w", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("memory: delete %q: rows affected: %w", id, err)
		}
		if n == 0 {
			return fmt.Errorf("memory: delete %q: %w", id, ErrNotFound)
		}
		return nil
	})
}

// DeleteMany permanently removes every memory in ids in one transaction:
// either all of them go or none do. Like Delete it is not a lifecycle move
// and records nothing; callers gate it themselves (internal/gc.Prune, behind
// `mom prune --apply`).
//
// Unlike Delete it does not leave cleanup to the schema alone. Each
// memory's tags, evidence and relations (in both directions) are deleted
// explicitly, and a memory whose supersedes_id pointed at a deleted one keeps
// living with that pointer cleared, so the result is the same whether or not
// the connection enforces foreign keys, and nothing is left for
// internal/gc's orphan sweep to find. memories_fts is kept in sync by the
// triggers in migration 0003, which fire on each of those deletes.
//
// It returns how many memory rows were deleted. An id that does not exist is
// skipped, not an error: the intent (that it be gone) already holds.
func (s *Store) DeleteMany(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	var deleted int
	err := db.RetryBusy(db.BusyRetryBudget, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memory: delete many: begin transaction: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		deleted = 0
		for _, id := range ids {
			steps := []struct {
				what, query string
				args        []any
			}{
				{"clear successors' supersedes_id", `UPDATE memories SET supersedes_id = NULL WHERE supersedes_id = ?`, []any{id}},
				{"delete relations", `DELETE FROM memory_relations WHERE memory_id = ? OR related_memory_id = ?`, []any{id, id}},
				{"delete evidence", `DELETE FROM memory_evidence WHERE memory_id = ?`, []any{id}},
				{"delete tags", `DELETE FROM memory_tags WHERE memory_id = ?`, []any{id}},
			}
			for _, step := range steps {
				if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
					return fmt.Errorf("memory: delete many: %s for %q: %w", step.what, id, err)
				}
			}

			res, err := tx.ExecContext(ctx, `DELETE FROM memories WHERE id = ?`, id)
			if err != nil {
				return fmt.Errorf("memory: delete many: delete %q: %w", id, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("memory: delete many: rows affected for %q: %w", id, err)
			}
			deleted += int(n)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("memory: delete many: commit: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}

// Filter selects which memories List returns. Every field is optional; the
// zero value (nil for pointers, "" for strings) means "unset" and that
// field is not filtered on. Type and Status take a typed enum pointer
// rather than a raw string so an unset filter can't be confused with the
// (invalid) empty-string enum value.
type Filter struct {
	ProjectID    *string
	Organization *string
	Component    *string
	WorkstreamID *string
	Type         *MemoryType
	Status       *Status
}

// List returns memories matching every set field of filter, ordered by id
// for stable output. It builds a parameterized WHERE clause — filter
// values are always passed as placeholder arguments, never concatenated
// into the SQL string. Tags and evidence are not populated on the returned
// memories; call Get for those.
func (s *Store) List(ctx context.Context, filter Filter) ([]*Memory, error) {
	query := `
		SELECT id, type, status, project_id, organization, component,
			workstream_id, title, summary, body, confidence, importance,
			supersedes_id, created_at, updated_at, last_used_at,
			successful_uses, harmful_uses
		FROM memories`

	var (
		conds []string
		args  []any
	)
	if filter.ProjectID != nil {
		conds = append(conds, "project_id = ?")
		args = append(args, *filter.ProjectID)
	}
	if filter.Organization != nil {
		conds = append(conds, "organization = ?")
		args = append(args, *filter.Organization)
	}
	if filter.Component != nil {
		conds = append(conds, "component = ?")
		args = append(args, *filter.Component)
	}
	if filter.WorkstreamID != nil {
		conds = append(conds, "workstream_id = ?")
		args = append(args, *filter.WorkstreamID)
	}
	if filter.Type != nil {
		conds = append(conds, "type = ?")
		args = append(args, string(*filter.Type))
	}
	if filter.Status != nil {
		conds = append(conds, "status = ?")
		args = append(args, string(*filter.Status))
	}

	if len(conds) > 0 {
		query += " WHERE "
		for i, c := range conds {
			if i > 0 {
				query += " AND "
			}
			query += c
		}
	}
	query += " ORDER BY id"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("memory: list: %w", err)
	}
	defer rows.Close()

	var results []*Memory
	for rows.Next() {
		m := &Memory{}
		var typ, status string
		if err := rows.Scan(
			&m.ID, &typ, &status, &m.ProjectID, &m.Organization, &m.Component,
			&m.WorkstreamID, &m.Title, &m.Summary, &m.Body, &m.Confidence,
			&m.Importance, &m.SupersedesID, &m.CreatedAt, &m.UpdatedAt,
			&m.LastUsedAt, &m.SuccessfulUses, &m.HarmfulUses,
		); err != nil {
			return nil, fmt.Errorf("memory: list: scan row: %w", err)
		}
		m.Type = MemoryType(typ)
		m.Status = Status(status)
		results = append(results, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: list: read rows: %w", err)
	}

	return results, nil
}

// ProjectSummary is one distinct project_id found among stored memories,
// with enough at-a-glance detail (memory count, most recent activity) for a
// caller to pick a --project/"project" value for "search"/"context" without
// first having to guess or already know every project mom holds memory for.
type ProjectSummary struct {
	ProjectID    string
	Organization string
	MemoryCount  int64
	LastActivity time.Time
}

// ListProjects returns every distinct non-empty project_id among stored
// memories (any lifecycle status — this is a discovery aid, not a
// retrieval-eligibility view), most recently active first (by each
// project's own MAX(updated_at)). Organization is the most recently used
// organization value seen for that project_id (memories.organization is
// per-row, not enforced consistent per project, but in practice is the same
// value every time). A memory with no project_id set (global scope) is not
// its own "project" and is excluded. Returns an empty, non-nil slice (never
// an error) when no memory has a project_id set.
func (s *Store) ListProjects(ctx context.Context) ([]ProjectSummary, error) {
	// last_activity is a correlated subquery selecting the real updated_at
	// column, not a MAX(updated_at) aggregate: the sqlite driver applies
	// its TIMESTAMP -> time.Time conversion by a column's declared type,
	// which an aggregate function's output does not carry, so scanning
	// MAX(updated_at) directly into a time.Time fails.
	rows, err := s.db.QueryContext(ctx, `
		SELECT project_id,
			(SELECT organization FROM memories m2
				WHERE m2.project_id = m.project_id AND m2.organization IS NOT NULL AND m2.organization != ''
				ORDER BY m2.updated_at DESC LIMIT 1),
			COUNT(*),
			(SELECT updated_at FROM memories m3
				WHERE m3.project_id = m.project_id
				ORDER BY m3.updated_at DESC LIMIT 1)
		FROM memories m
		WHERE project_id IS NOT NULL AND project_id != ''
		GROUP BY project_id
		ORDER BY 4 DESC`)
	if err != nil {
		return nil, fmt.Errorf("memory: list projects: %w", err)
	}
	defer rows.Close()

	results := []ProjectSummary{}
	for rows.Next() {
		var p ProjectSummary
		var organization sql.NullString
		if err := rows.Scan(&p.ProjectID, &organization, &p.MemoryCount, &p.LastActivity); err != nil {
			return nil, fmt.Errorf("memory: list projects: scan row: %w", err)
		}
		p.Organization = organization.String
		results = append(results, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: list projects: read rows: %w", err)
	}
	return results, nil
}

// prepare is the one gate every new memory row passes before it is written
// (Create and Supersede both route through it): validateMemory's checks, then
// completing a host-less project key against the keys the database knows
// (resolveHostlessProject).
func (s *Store) prepare(ctx context.Context, m *Memory) error {
	if m.ProjectID.Valid {
		key, err := project.ResolveAlias(ctx, s.db, m.ProjectID.String)
		if err != nil {
			return err
		}
		m.ProjectID.String = key
	}
	if err := validateMemory(m); err != nil {
		return err
	}
	return s.resolveHostlessProject(ctx, m)
}

// validateMemory checks m before Create/Supersede write it: a memory must
// say what it is (non-blank title) and what it means (non-blank summary),
// its enum fields must be valid (reusing the Valid() methods defined in
// memory.go so validation logic lives in exactly one place), and a set
// project id is validated and normalized in place (see
// validateAndNormalizeProjectID) — this is the one place both Create and
// Supersede route every new memory row through before it reaches
// insertMemoryTx, so it is the single enforcement point for every write
// surface (mom_remember, mom_supersede, "mom remember", "mom supersede",
// automated candidate extraction).
//
// The blank-content check exists because a memory with no summary is not
// knowledge, it is an artifact: automatic context and mom_search print
// exactly title and summary, so a row without them injects an empty line
// under a score, and nothing in mom can say what it was for. Every surface
// above already supplies both; this makes that a guarantee rather than a
// habit (mom_remember had the check, `mom remember --summary ""` did not).
func validateMemory(m *Memory) error {
	if err := validateContent(m.Title, m.Summary); err != nil {
		return err
	}
	if !m.Type.Creatable() {
		return fmt.Errorf("memory: type %q is not creatable (use mom_workstream_set for workstream-state)", m.Type)
	}
	if !m.Status.Valid() {
		return fmt.Errorf("memory: invalid status %q", m.Status)
	}
	// Importance is nullable per the schema; only validate it when set.
	if err := validateImportance(m.Importance); err != nil {
		return err
	}
	if err := validateAndNormalizeProjectID(m); err != nil {
		return err
	}
	return nil
}

// validateContent rejects a memory whose title or summary is blank. It is
// shared by validateMemory (new rows) and Update (edited rows), so a memory
// cannot be emptied after the fact either.
func validateContent(title, summary string) error {
	if strings.TrimSpace(title) == "" {
		return errors.New("memory: title is required")
	}
	if strings.TrimSpace(summary) == "" {
		return errors.New("memory: summary is required")
	}
	return nil
}

// validateAndNormalizeProjectID checks m.ProjectID, if set, is a
// recognizable project identity (project.ValidateProjectID) and rewrites
// it to that function's normalized form in place. An unset (global-scope)
// project_id is left untouched — a memory with no project scope has
// nothing to validate.
//
// project_id is free-text at every write surface (mom_remember's
// project_id, "mom remember --project", cross-project overrides on "mom
// search --project"/"mom context --project") with no registry to check
// spelling against — a single typo ("punokawan" for "punakawan")
// previously forked a brand-new, permanently separate project bucket with
// nothing to notice it happened. Requiring a real git URL shape catches
// that class of typo outright: a bare misspelled word simply doesn't
// normalize.
func validateAndNormalizeProjectID(m *Memory) error {
	if !m.ProjectID.Valid || strings.TrimSpace(m.ProjectID.String) == "" {
		return nil
	}
	normalized, err := project.ValidateProjectID(m.ProjectID.String)
	if err != nil {
		return fmt.Errorf("memory: invalid project_id: %w", err)
	}
	m.ProjectID.String = normalized
	return nil
}

// validateImportance checks imp against the Importance enum's Valid()
// method when it is non-null, since imp is stored as a plain
// sql.NullString on Memory rather than a typed Importance (see memory.go).
func validateImportance(imp sql.NullString) error {
	if !imp.Valid {
		return nil
	}
	if !Importance(imp.String).Valid() {
		return fmt.Errorf("memory: invalid importance %q", imp.String)
	}
	return nil
}
