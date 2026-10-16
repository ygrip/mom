// snapshot.go adds a revision-aware wrapper around RetrieveEligible
// (exclude.go) for MOM_IMPLEMENTATION_PLAN_v2.md §52 (Shared Knowledge
// Revisions, bd task mom-7gy.5): "each automatic retrieval records the
// revision it used."
package retrieval

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"mom/internal/memory"
)

// RetrieveEligibleSnapshot runs the same retrieval as RetrieveEligible and
// additionally returns the global knowledge revision (internal/memory's
// GetRevision, §52) that was current at retrieval time, so a caller can
// record which revision a turn's context came from — e.g. to populate
// daemon Response.Revision alongside Response.Context, or to stamp a
// session's knowledge_revision watermark (sessions.knowledge_revision,
// internal/db/migrations/0006_session_model.sql).
//
// It does not change RetrieveEligible's own signature or behavior; this is
// an additive wrapper for callers that need the revision alongside the
// results, while existing callers of RetrieveEligible are unaffected.
//
// Snapshot approach and its limitations:
//
// This reads the revision counter FIRST, then runs the retrieval query
// itself, as two separate statements — not one enclosing transaction. That
// is a deliberate, documented approximation, not a true MVCC snapshot:
//
//   - It is read-only, so it never blocks or is blocked by a concurrent
//     verified-knowledge write the way a write transaction would.
//   - If a write (Update/TransitionStatus/Supersede in internal/memory,
//     each of which bumps the revision in the same transaction as its
//     data change) commits in the gap between this function's revision
//     read and its retrieval query, the returned revision can be one (or
//     more) behind the data the query actually observes — i.e. this
//     under-reports rather than over-reports the revision a rare race can
//     make it look slightly stale, never wrong in the more dangerous
//     direction of claiming a newer revision than what was actually read.
//   - It never claims false precision: it does not attempt to detect or
//     retry on that race, since §52's own worked example only requires
//     that a turn's snapshot be internally consistent and that revisions
//     never appear to go backwards across turns — both of which still
//     hold here, because GetRevision's value only ever increases and this
//     function reads it no later than the data it accompanies.
//   - SQLite's WAL mode (internal/db.Open) already gives every read within
//     this function a consistent view for its own query — the
//     approximation here is only about the two-statement (revision, then
//     results) pairing being non-atomic with respect to a third,
//     concurrently-committing writer, not about either statement's own
//     internal consistency.
//
// This read-then-query order (rather than query-then-read) is the safer of
// the two simple orderings: reading the revision after the query could
// instead report a NEWER revision than the results actually reflect (a
// write landing between the query and the later revision read), which
// would violate §52's guarantee that a turn's snapshot is internally
// consistent. Under-reporting is comparatively benign — worst case, a
// caller treats a result set as slightly less fresh than it actually was,
// which self-corrects on the very next retrieval.
func RetrieveEligibleSnapshot(
	ctx context.Context,
	db *sql.DB,
	q Query,
	req RequestScope,
	now time.Time,
	cfg RankConfig,
) ([]RankedResult, int64, error) {
	revision, err := memory.GetRevision(ctx, db)
	if err != nil {
		return nil, 0, fmt.Errorf("retrieval: retrieve eligible snapshot: %w", err)
	}

	results, err := RetrieveEligible(ctx, db, q, req, now, cfg)
	if err != nil {
		return nil, 0, err
	}

	return results, revision, nil
}
