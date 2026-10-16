// revision.go implements the global knowledge revision counter
// (MOM_IMPLEMENTATION_PLAN_v2.md §52 Shared Knowledge Revisions, bd task
// mom-7gy.5) on top of the single-row `knowledge_revision` table created by
// internal/db/migrations/0007_knowledge_revision.sql.
//
// Which writes bump the revision (product decision):
//
// §52 says the counter bumps on "verified-knowledge writes", and the plan's
// own worked example ("Codex publishes verified knowledge -> revision
// 1843") is specifically about knowledge becoming authoritative, not about
// knowledge merely being drafted. Combined with §9's lifecycle rule that
// only `verified`/`active` memories are eligible for automatic retrieval,
// that means:
//
//   - Store.Create of a brand-new memory does NOT bump the revision. A
//     freshly created memory is always StatusCandidate (see
//     dispatchRemember and every other caller) — not yet verified,
//     not retrieval-eligible, so nothing an automatic retrieval could
//     observe has actually changed.
//   - Store.TransitionStatus DOES bump the revision, but only when `to` is
//     StatusVerified or StatusActive — the transitions that make a memory
//     (newly) eligible for automatic retrieval. A transition to e.g.
//     `disputed`, `invalidated`, `deprecated`, or `superseded` removes
//     knowledge from eligibility, which is also a real change in what a
//     retrieval would see, but the plan's wording and worked example are
//     specifically about *publishing* verified knowledge, so this
//     implementation only bumps on entry into an eligible state, not exit.
//   - Store.Update DOES bump the revision, but only when the memory's
//     post-update status is verified or active: editing the title/summary/
//     body/importance/etc. of a memory that already is (or is about to
//     become, via this same Update call) part of the eligible set changes
//     what a retrieval would render for it. Updating a still-candidate
//     memory's fields does not, for the same reason Create doesn't.
//   - Store.Supersede ALWAYS bumps the revision. Supersede is only ever
//     called on a currently-StatusActive memory (its own precondition), so
//     every call necessarily changes what is currently active — the old
//     head stops being eligible and, whenever newMemory.Status is itself
//     verified/active, a new head takes over — either way the eligible set
//     changes, so this is unconditional rather than keyed off newMemory's
//     status the way Update/TransitionStatus are.
//
// Each bump happens INSIDE the same transaction as the write it accompanies
// (see bumpRevisionTx and its call sites in store.go/supersede.go), so a
// verified-knowledge write and its revision bump either both land or
// neither does.
package memory

import (
	"context"
	"database/sql"
	"fmt"
)

// GetRevision returns the current value of the global knowledge revision
// counter. It never returns a negative value, and successive calls never
// observe the value decrease (nothing in this package ever decrements it).
func GetRevision(ctx context.Context, db *sql.DB) (int64, error) {
	var rev int64
	err := db.QueryRowContext(ctx,
		`SELECT revision FROM knowledge_revision WHERE id = 1`,
	).Scan(&rev)
	if err != nil {
		return 0, fmt.Errorf("memory: get revision: %w", err)
	}
	return rev, nil
}

// BumpRevision atomically increments the global knowledge revision by
// exactly one, in its own standalone transaction. Production write paths
// (Update, TransitionStatus, Supersede) do not call this directly — they
// call bumpRevisionTx so the increment lands in the SAME transaction as the
// write it accompanies. BumpRevision exists for callers (and tests) that
// need to bump the counter on its own, e.g. the concurrent-increment
// correctness test in revision_test.go, which is exactly why it is
// exported.
func BumpRevision(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: bump revision: begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := bumpRevisionTx(ctx, tx); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: bump revision: commit: %w", err)
	}
	return nil
}

// bumpRevisionTx increments the knowledge_revision row by one within an
// already-open transaction, without beginning or committing anything
// itself — the transaction-scoped core BumpRevision, Update,
// TransitionStatus, and Supersede all use so the increment is always part
// of the same atomic unit as the write that earned it.
//
// The UPDATE is a single-row, single-statement `revision = revision + 1`:
// SQLite serializes writers (a write transaction holds the database's one
// write lock for its duration), so this can never lose a concurrent
// increment — a second writer simply waits (up to the configured
// busy_timeout, see internal/db.Open) for the lock rather than reading a
// stale value and overwriting it.
func bumpRevisionTx(ctx context.Context, tx *sql.Tx) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE knowledge_revision SET revision = revision + 1 WHERE id = 1`,
	)
	if err != nil {
		return fmt.Errorf("memory: bump revision: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("memory: bump revision: rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("memory: bump revision: knowledge_revision row (id=1) not found; is the db migrated?")
	}
	return nil
}
