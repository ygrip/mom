// dispute.go implements §53's conflict-resolution half (mom-u2z.4):
// MarkDisputed puts two conflicting memories into the non-authoritative
// `disputed` state, and ResolveDispute later settles a dispute in favor of
// one side. Both reuse AddEvidence/TransitionStatus exactly like promote.go
// does for the promotion paths — no new persistence mechanism, so a
// disputed memory's evidence and the resolution's own evidence are all
// queryable via the same Store.Get/AddEvidence surface a caller already
// knows.
//
// §53 lists five resolution sources: test evidence, accepted Punakawan
// review/delivery, explicit user decision, stronger verified evidence, and
// explicit supersession. ResolveDispute serves the first four generically —
// each is just a caller-supplied evidenceText string naming which source
// won, so "test evidence" and "explicit user decision" differ only in what
// string the caller passes, not in code path. The fifth (explicit
// supersession) is intentionally NOT folded into ResolveDispute: Supersede
// already exists, requires its old side to be StatusActive, and produces a
// full supersedes_id chain — a caller resolving a dispute where the losing
// side was previously active should call Store.Supersede directly for that
// richer history, not this function (see ResolveDispute's doc for why).
// Punakawan review/delivery is not wired to any external system in this
// codebase — a caller invokes ResolveDispute with an evidenceText
// describing the accepted Punakawan review, and that is the entire
// integration point; there is no Punakawan client here to build.
package memory

import "context"

// MarkDisputed transitions both aID and bID to StatusDisputed, first
// recording reason as evidence on each so the conflict itself is
// auditable — a later reader of either memory's evidence can see why it
// was disputed, not just that it was. Both attempts run even if one fails
// (e.g. aID is in a status with no legal edge to disputed): the function
// returns the first error encountered, if any, but does not stop partway
// through the pair, since disputing only one side of a detected conflict
// would leave the other silently coexisting as unchallenged truth — the
// exact outcome §53 requires avoiding.
func (s *Store) MarkDisputed(ctx context.Context, aID, bID, reason string) error {
	var firstErr error
	for _, id := range []string{aID, bID} {
		if err := s.AddEvidence(ctx, id, "disputed: "+reason); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := s.TransitionStatus(ctx, id, StatusDisputed); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// ResolveDispute settles a dispute in winnerID's favor: winnerID is
// transitioned to winnerStatus (StatusVerified or StatusActive — any
// status with a legal disputed -> * edge; TransitionStatus enforces this,
// ResolveDispute does not re-check it) with evidenceText attached naming
// the resolution source (§53: test evidence / accepted Punakawan
// review-delivery / explicit user decision / stronger verified evidence),
// and loserID is transitioned to StatusInvalidated with a note referencing
// winnerID — matching §53's "B -> rejected or superseded" outcome via the
// "rejected" ~ "invalidated" equivalence lifecycle.go's package doc already
// establishes. If loserID's prior status was StatusActive and the caller
// wants a full supersedes_id chain instead of a plain invalidation, use
// Store.Supersede(ctx, loserID, winnerMemory) in place of this function —
// ResolveDispute always invalidates rather than superseding, since it has
// no new memory row to supersede loserID with (winnerID already exists).
//
// Both memories keep every evidence row they already had — like
// PromoteWithEvidence, this only ever appends evidence, never deletes it —
// so a resolved dispute's full reasoning (the original conflict, and the
// resolution) stays queryable via Store.Get on either side.
func (s *Store) ResolveDispute(ctx context.Context, winnerID string, winnerStatus Status, loserID, evidenceText string) error {
	if err := s.AddEvidence(ctx, winnerID, "dispute resolved: "+evidenceText); err != nil {
		return err
	}
	if err := s.TransitionStatus(ctx, winnerID, winnerStatus); err != nil {
		return err
	}
	if err := s.AddEvidence(ctx, loserID, "dispute lost to "+winnerID+": "+evidenceText); err != nil {
		return err
	}
	return s.TransitionStatus(ctx, loserID, StatusInvalidated)
}
