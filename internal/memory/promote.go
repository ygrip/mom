// promote.go implements candidate promotion with evidence (mom-u2z.2,
// MOM_IMPLEMENTATION_PLAN_v2.md §21 Promotion Rules). AddEvidence and
// PromoteWithEvidence are the one shared mechanism behind all five
// promotion paths §21 describes: explicit user instruction (§21.1) and
// manual candidate review (§21.5) call PromoteWithEvidence directly with a
// human-authored evidence string; the automatic detectors in
// internal/daemon (test-backed evidence §21.3, repeated independent
// evidence §21.4) call the same function with a machine-derived one.
// Explicit agent decision (§21.2) is already served by dispatchRemember's
// existing r.Status override — creating a memory directly at
// StatusVerified with caller-supplied Evidence needs no new code here.
package memory

import (
	"context"
	"fmt"
	"time"

	"mom/internal/db"
)

// AddEvidence appends one evidence row to the memory identified by id,
// independent of its current status or any lifecycle transition. It
// returns an error if the write fails; it does not check that id exists
// first (an evidence row for a since-deleted memory is not possible in
// practice since memories are never hard-deleted outside of gc, and a
// foreign-key violation would surface as an error here regardless).
func (s *Store) AddEvidence(ctx context.Context, id, evidenceText string) error {
	return db.RetryBusy(db.BusyRetryBudget, func() error {
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO memory_evidence (memory_id, evidence, created_at) VALUES (?, ?, ?)`,
			id, evidenceText, time.Now().UTC(),
		)
		if err != nil {
			return fmt.Errorf("memory: add evidence to %q: %w", id, err)
		}
		return nil
	})
}

// PromoteWithEvidence attaches evidenceText to the memory identified by id
// via AddEvidence, then transitions it to verified via TransitionStatus
// (§21). TransitionStatus enforces the lifecycle graph (id must currently
// be a candidate — or another status with a legal edge to verified — or
// the transition is rejected), bumps the knowledge revision, and records
// the candidate_promotions metric, exactly as any other transition into
// verified does; PromoteWithEvidence adds nothing beyond the evidence
// attachment on top of that existing, already-tested mechanism.
//
// If the transition fails, the evidence row added just before it is left
// in place: the candidate simply gained supporting evidence and remains
// whatever status it was, which is consistent with "a candidate with no
// qualifying evidence stays a candidate" — evidence alone never forces a
// transition outside the lifecycle graph.
func (s *Store) PromoteWithEvidence(ctx context.Context, id, evidenceText string) error {
	if err := s.AddEvidence(ctx, id, evidenceText); err != nil {
		return err
	}
	return s.TransitionStatus(ctx, id, StatusVerified)
}
