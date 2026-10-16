// invalidate.go implements InvalidateWithReason — the mirror image of
// promote.go's PromoteWithEvidence for the "this was wrong" outcome
// (MOM_IMPLEMENTATION_PLAN_v2.md §9 Memory Lifecycle, §53 conflict
// handling). A memory that is simply wrong (not merely out of date — that's
// Store.Supersede's job) moves to StatusInvalidated via this one shared
// mechanism, whether triggered by a human correcting a mistake (cmd/mom's
// `mom invalidate`, internal/mcp's mom_invalidate) or by existing callers
// such as internal/gc's stale-candidate expiry and candidates.go's
// `mom candidate reject` (both already call Store.TransitionStatus directly
// for the same outcome; this file adds nothing they need, only the optional
// evidence-first path a deliberate correction benefits from).
package memory

import "context"

// InvalidateWithReason optionally records reasonText as evidence on the
// memory identified by id, then transitions it to invalidated via
// TransitionStatus, which enforces the lifecycle graph in lifecycle.go —
// only candidate, verified, active, and disputed memories can be
// invalidated this way; anything already terminal (superseded, deprecated,
// invalidated) is rejected with a clear error, and the row is left
// untouched.
//
// reasonText may be empty: invalidating a memory does not require an
// explanation, and no evidence row is added when there is none to record.
// If TransitionStatus fails, any evidence already added is left in place
// (mirroring PromoteWithEvidence's own documented behavior) — the memory
// simply gained a note explaining why someone tried to invalidate it.
func (s *Store) InvalidateWithReason(ctx context.Context, id, reasonText string) error {
	if reasonText != "" {
		if err := s.AddEvidence(ctx, id, reasonText); err != nil {
			return err
		}
	}
	return s.TransitionStatus(ctx, id, StatusInvalidated)
}
