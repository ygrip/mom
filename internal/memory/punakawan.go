// punakawan.go implements Punakawan evidence integration (mom-1k1.2,
// MOM_IMPLEMENTATION_PLAN_v2.md §57 Punakawan Interoperability). Mom and
// Punakawan keep physically separate databases; Punakawan owns the delivery
// and audit trail, Mom owns the durable decision. The integration runs in
// both directions:
//
//   - Mom -> Punakawan: MomReference formats a mom://<type>/<id> URI (§57's
//     own example: "mom://decision/D041") for a memory, so Punakawan can
//     persist a reference to it (e.g. under a delivery's mom_refs) without
//     copying the memory's content.
//   - Punakawan -> Mom: PromoteFromDelivery accepts an accepted-delivery
//     signal as promotion evidence for a linked candidate. §57's own
//     example identifies a delivery by a bare id ("DELIVERY-44"), not a
//     URI, and dispute.go's ResolveDispute already treats "accepted
//     Punakawan review/delivery" the same way: an opaque caller-supplied
//     string naming the delivery, with no scheme to validate — Mom has no
//     Punakawan client here and never fetches or expands whatever the
//     reference points at. PromoteFromDelivery only rejects an empty
//     string, matching the minimal validation the rest of this codebase's
//     opaque-reference acceptors use.
package memory

import (
	"context"
	"fmt"
	"strings"
)

// MomReference formats the mom:// reference URI for a memory, e.g.
// "mom://decision/D041" for a memory of Type "decision" and ID "D041"
// (§57's own example). It is pure formatting over already-stored fields —
// Mom does not persist this string anywhere; a caller (e.g. `mom get`,
// `mom handoff`, or the MCP tools) produces it on demand from a Memory it
// already has.
func MomReference(memoryType MemoryType, memoryID string) string {
	return fmt.Sprintf("mom://%s/%s", memoryType, memoryID)
}

// PromoteFromDelivery accepts an accepted Punakawan delivery as promotion
// evidence for the candidate identified by id (§57: "a successful Punakawan
// lifecycle provides high-quality evidence to Mom" / "Mom candidate may be
// promoted"). deliveryRef identifies the accepted delivery (e.g.
// "DELIVERY-44", matching §57's own example) and is stored verbatim as
// evidence text; it is rejected only if empty/whitespace, since Mom does
// not otherwise parse or validate a delivery identifier's shape.
//
// This is evidence exchange only, exactly like AddCodepediaReference: Mom
// stores deliveryRef via the existing PromoteWithEvidence mechanism and
// never a Punakawan delivery, task, review, or workflow object. An accepted
// delivery is treated as an explicit, human-reviewed approval signal — the
// same strength of evidence as manual candidate review (§21.5) — so,
// matching that path's own candidate->verified->active promotion (see
// cmd/mom/candidates.go's approve command), PromoteFromDelivery promotes
// all the way to active, not just verified.
func (s *Store) PromoteFromDelivery(ctx context.Context, id, deliveryRef string) error {
	if strings.TrimSpace(deliveryRef) == "" {
		return fmt.Errorf("memory: delivery reference must not be empty")
	}
	if err := s.PromoteWithEvidence(ctx, id, "accepted Punakawan delivery: "+deliveryRef); err != nil {
		return err
	}
	return s.TransitionStatus(ctx, id, StatusActive)
}
