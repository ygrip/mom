// Package gc implements mom's retention sweep (mom-6cz.5,
// MOM_IMPLEMENTATION_PLAN_v2.md §31): removing expired events, cleaning
// orphan memory_tags/memory_evidence/memory_relations rows, checkpointing
// the WAL, processing any recovery backlog, and expiring stale candidate
// memories. It never touches a verified or superseded memory row — that
// invariant is the whole point of retention being about events and
// unreviewed candidates, not durable knowledge.
//
// Every write here goes through internal/db.RetryBusy so a sweep run while
// the daemon is actively serving traffic backs off and retries on
// SQLITE_BUSY/SQLITE_LOCKED instead of erroring out from lock contention
// (§31 "gc is safe to run while the daemon serves traffic").
package gc

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"mom/internal/db"
	"mom/internal/events"
	"mom/internal/memory"
	"mom/internal/recovery"
)

// failedEventTypes are the event types §31 means by "failed events" —
// retained for RetentionConfig.FailedEventsDays instead of the shorter
// RetentionConfig.EventsDays every other event type gets. There is no
// success/failure column on the events table (see internal/journal's
// schema); classifying by these two types is the simplest reading of
// "failed events" that internal/events' EventType vocabulary supports.
var failedEventTypes = []events.EventType{events.EventError, events.EventToolFailure}

// Result reports what one Run call actually did, for CLI/log output and
// for tests to assert against without re-querying the DB themselves.
type Result struct {
	EventsDeleted            int64
	OrphanTagsDeleted        int64
	OrphanEvidenceDeleted    int64
	OrphanRelationsDeleted   int64
	CandidatesExpired        int64
	RecoveryFilesImported    int
	RecoveryFilesOnDiskAfter int
}

// Options controls one Run call. RecoveryDir is optional: an empty string
// skips the recovery-backlog step (e.g. a caller that only wants the DB
// swept, such as a focused test).
type Options struct {
	EventsDays          int
	FailedEventsDays    int
	CandidateExpiryDays int
	RecoveryDir         string
}

// Run performs one retention sweep against sqlDB using opts, returning
// what it did. now is caller-supplied (rather than time.Now() internally)
// so tests can seed rows relative to a fixed clock instead of racing real
// wall-clock time.
func Run(ctx context.Context, sqlDB *sql.DB, opts Options, now time.Time) (Result, error) {
	var result Result

	if opts.RecoveryDir != "" {
		imported, err := recovery.Import(ctx, sqlDB, opts.RecoveryDir)
		if err != nil {
			// Retention still runs: one bad recovery file must not stop it.
			log.Printf("gc: import recovery backlog: %v", err)
		}
		result.RecoveryFilesImported = imported

		remaining, err := countRecoveryFiles(opts.RecoveryDir)
		if err != nil {
			return result, fmt.Errorf("gc: count remaining recovery backlog: %w", err)
		}
		result.RecoveryFilesOnDiskAfter = remaining
	}

	if err := db.RetryBusy(db.BusyRetryBudget, func() error {
		n, err := deleteExpiredEvents(ctx, sqlDB, opts.EventsDays, opts.FailedEventsDays, now)
		result.EventsDeleted = n
		return err
	}); err != nil {
		return result, fmt.Errorf("gc: delete expired events: %w", err)
	}

	if err := db.RetryBusy(db.BusyRetryBudget, func() error {
		tags, evidence, relations, err := deleteOrphanRows(ctx, sqlDB)
		result.OrphanTagsDeleted = tags
		result.OrphanEvidenceDeleted = evidence
		result.OrphanRelationsDeleted = relations
		return err
	}); err != nil {
		return result, fmt.Errorf("gc: clean orphan rows: %w", err)
	}

	n, err := expireStaleCandidates(ctx, sqlDB, opts.CandidateExpiryDays, now)
	result.CandidatesExpired = n
	if err != nil {
		return result, fmt.Errorf("gc: expire stale candidates: %w", err)
	}

	if opts.RecoveryDir != "" {
		if err := db.RetryBusy(db.BusyRetryBudget, func() error {
			return pruneImportMarkers(ctx, sqlDB, opts.EventsDays, now)
		}); err != nil {
			return result, fmt.Errorf("gc: prune recovery import markers: %w", err)
		}
	}

	if err := db.RetryBusy(db.BusyRetryBudget, func() error {
		return compactIfSparse(ctx, sqlDB)
	}); err != nil {
		return result, fmt.Errorf("gc: compact database: %w", err)
	}

	// A checkpoint reclaims WAL space after the deletes above; it is safe
	// to run alongside concurrent readers/writers (SQLite blocks only the
	// checkpoint itself on a held write lock, retried the same way as any
	// other writer here) and cheap enough to run unconditionally rather
	// than gating it on "did this sweep delete enough to bother".
	if err := db.RetryBusy(db.BusyRetryBudget, func() error {
		_, err := sqlDB.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`)
		return err
	}); err != nil {
		return result, fmt.Errorf("gc: checkpoint WAL: %w", err)
	}

	return result, nil
}

// pruneImportMarkers drops markers for recovery files imported long ago. The
// preceding Import removed their files, so nothing can be imported twice.
func pruneImportMarkers(ctx context.Context, sqlDB *sql.DB, days int, now time.Time) error {
	cutoff := now.AddDate(0, 0, -days).UTC().Format(time.DateTime)
	_, err := sqlDB.ExecContext(ctx, `DELETE FROM imported_recovery_files WHERE imported_at < ?`, cutoff)
	return err
}

// Deleted rows leave free pages that SQLite reuses but never returns to the
// filesystem. Rewrite the file only once that space is worth the cost.
const (
	minReclaimableBytes = 4 << 20
	minFreePageShare    = 0.25
)

func compactIfSparse(ctx context.Context, sqlDB *sql.DB) error {
	var freePages, totalPages, pageSize int64
	err := sqlDB.QueryRowContext(ctx,
		`SELECT freelist_count, page_count, page_size
		 FROM pragma_freelist_count(), pragma_page_count(), pragma_page_size()`,
	).Scan(&freePages, &totalPages, &pageSize)
	if err != nil {
		return fmt.Errorf("read page counts: %w", err)
	}

	if freePages*pageSize < minReclaimableBytes || float64(freePages) < minFreePageShare*float64(totalPages) {
		return nil
	}
	if _, err := sqlDB.ExecContext(ctx, `VACUUM`); err != nil {
		return err
	}
	// In WAL mode the rebuilt database sits in the WAL until it is truncated.
	_, err = sqlDB.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}

// countRecoveryFiles counts on-disk recovery files remaining in dir after
// recovery.Import has run — normally 0, since Import already
// imports-and-deletes every file it can (see internal/recovery's
// mark-then-delete doc comment); a non-zero count means Import itself hit
// an error partway through this run (already surfaced separately) or a
// file is mid-write by a concurrent hook. ".jsonl" mirrors
// internal/recovery's unexported recoveryFileExt.
func countRecoveryFiles(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".jsonl") {
			count++
		}
	}
	return count, nil
}

// deleteExpiredEvents removes rows from `events` older than their
// retention window: failedEventTypes get failedDays, everything else gets
// rawDays.
func deleteExpiredEvents(ctx context.Context, sqlDB *sql.DB, rawDays, failedDays int, now time.Time) (int64, error) {
	rawCutoff := now.AddDate(0, 0, -rawDays).UTC()
	failedCutoff := now.AddDate(0, 0, -failedDays).UTC()

	placeholders := strings.Repeat("?, ", len(failedEventTypes))
	placeholders = strings.TrimSuffix(placeholders, ", ")

	// The IN-list appears twice in the query (once per branch of the OR),
	// so its args need to appear twice too, in the same order.
	query := fmt.Sprintf(
		`DELETE FROM events
		 WHERE (type NOT IN (%s) AND created_at < ?)
		    OR (type IN (%s) AND created_at < ?)`,
		placeholders, placeholders,
	)
	args := make([]interface{}, 0, len(failedEventTypes)*2+2)
	for _, t := range failedEventTypes {
		args = append(args, string(t))
	}
	args = append(args, rawCutoff)
	for _, t := range failedEventTypes {
		args = append(args, string(t))
	}
	args = append(args, failedCutoff)

	res, err := sqlDB.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// deleteOrphanRows removes memory_tags/memory_evidence/memory_relations
// rows whose parent memory_id (or, for memory_relations, either side) no
// longer exists in `memories`. Every one of these tables already has an ON
// DELETE CASCADE foreign key (migration 0002), so under normal operation
// with foreign_keys=ON (internal/db.Open always sets it) this should find
// nothing — it exists as the defensive sweep §31 explicitly asks for,
// covering any row that predates FK enforcement or reached the DB through
// some other path.
func deleteOrphanRows(ctx context.Context, sqlDB *sql.DB) (tags, evidence, relations int64, err error) {
	res, err := sqlDB.ExecContext(ctx,
		`DELETE FROM memory_tags WHERE memory_id NOT IN (SELECT id FROM memories)`)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("orphan memory_tags: %w", err)
	}
	tags, _ = res.RowsAffected()

	res, err = sqlDB.ExecContext(ctx,
		`DELETE FROM memory_evidence WHERE memory_id NOT IN (SELECT id FROM memories)`)
	if err != nil {
		return tags, 0, 0, fmt.Errorf("orphan memory_evidence: %w", err)
	}
	evidence, _ = res.RowsAffected()

	res, err = sqlDB.ExecContext(ctx,
		`DELETE FROM memory_relations
		 WHERE memory_id NOT IN (SELECT id FROM memories)
		    OR related_memory_id NOT IN (SELECT id FROM memories)`)
	if err != nil {
		return tags, evidence, 0, fmt.Errorf("orphan memory_relations: %w", err)
	}
	relations, _ = res.RowsAffected()

	return tags, evidence, relations, nil
}

// expireStaleCandidates transitions every `candidate` memory older than
// expiryDays (by created_at, since a candidate is never "updated" while
// waiting for review) to `invalidated` via memory.Store.TransitionStatus —
// reusing the same enforced-transition, revision-bumping path every other
// status change in this codebase goes through, rather than a raw UPDATE
// that would bypass internal/memory/lifecycle.go's legality check.
// `invalidated` is the lifecycle graph's existing terminal "this is not to
// be trusted or used going forward" state, reused here for "expired" the
// same way lifecycle.go's package doc already reuses it for a losing
// disputed side, rather than adding a new CHECK-constrained status purely
// for this (see lifecycle.go's candidate -> invalidated edge, added
// specifically for this).
func expireStaleCandidates(ctx context.Context, sqlDB *sql.DB, expiryDays int, now time.Time) (int64, error) {
	cutoff := now.AddDate(0, 0, -expiryDays).UTC()

	store := memory.NewStore(sqlDB)
	status := memory.StatusCandidate
	candidates, err := store.List(ctx, memory.Filter{Status: &status})
	if err != nil {
		return 0, fmt.Errorf("list candidates: %w", err)
	}

	var expired int64
	for _, m := range candidates {
		if m.CreatedAt.UTC().After(cutoff) {
			continue
		}
		if err := db.RetryBusy(db.BusyRetryBudget, func() error {
			return store.TransitionStatus(ctx, m.ID, memory.StatusInvalidated)
		}); err != nil {
			return expired, fmt.Errorf("expire candidate %q: %w", m.ID, err)
		}
		expired++
	}
	return expired, nil
}
