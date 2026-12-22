// lifecycle.go implements the memory lifecycle state machine (mom-bbw.6)
// described in MOM_IMPLEMENTATION_PLAN_v2.md §9 (Memory Lifecycle) and §53
// (Parallel-Agent Conflict Handling). It defines which Status -> Status
// transitions are legal, a Store method that enforces the graph when
// persisting a status change, and the automatic-retrieval eligibility rule
// from §9 ("Default automatic retrieval should include only: verified +
// active").
//
// Schema decision — "rejected" vs reusing "invalidated":
// §53 describes conflict resolution as "A -> active/verified, B -> rejected
// or superseded" for the losing side of a disputed pair. This package does
// NOT add a new "rejected" Status. internal/db/migrations/0002_memories.sql
// (which this task must not modify) already enforces a `status` CHECK
// constraint listing exactly seven values, and "rejected" is not one of
// them; adding it would require a new migration purely to widen a CHECK
// constraint for a status that means the same thing an existing status
// already covers. "invalidated" ("no longer holds / proven wrong") is
// semantically indistinguishable from "rejected" for a losing candidate in
// a dispute — both mean "this knowledge is not to be trusted or used going
// forward" — so a disputed memory's losing side transitions to either
// `invalidated` (reusing the existing status for the "rejected" outcome) or
// `superseded` (when the winning side explicitly supersedes it), matching
// the two outcomes §53 lists. No new migration was added.
package memory

import "fmt"

// legalTransitions is the adjacency list of the lifecycle graph: for each
// "from" status, the set of "to" statuses that may be transitioned into
// directly. Anything not listed here is an illegal transition, including
// staying in place (self-transitions are not modeled as a lifecycle move)
// and any transition from a status not present as a key (the terminal
// statuses `superseded` and `deprecated` have no outgoing edges).
//
// Graph (see package doc for the disputed resolution / "rejected" note):
//
//	candidate  -> verified, disputed, invalidated (§31 gc expiry)
//	verified   -> active, superseded, disputed, invalidated (a verified memory later found wrong)
//	active     -> superseded, deprecated, invalidated, disputed
//	disputed   -> active, verified (a side wins), invalidated, superseded (a side loses)
//	invalidated, superseded, deprecated -> (terminal, no outgoing edges)
//
// candidate -> invalidated exists solely for internal/gc's stale-candidate
// expiry (§31 "candidates until reviewed/expired"): a candidate that sits
// past its retention window without being reviewed is expired the same
// way a losing disputed side is — reusing `invalidated` ("no longer holds
// / not to be trusted") rather than adding a status purely to mean
// "expired", for the same reason the package doc above gives for not
// adding "rejected".
var legalTransitions = map[Status]map[Status]bool{
	StatusCandidate: {
		StatusVerified:    true,
		StatusDisputed:    true,
		StatusInvalidated: true,
	},
	StatusVerified: {
		StatusActive:      true,
		StatusSuperseded:  true,
		StatusDisputed:    true,
		StatusInvalidated: true,
	},
	StatusActive: {
		StatusSuperseded:  true,
		StatusDeprecated:  true,
		StatusInvalidated: true,
		StatusDisputed:    true,
	},
	StatusDisputed: {
		StatusActive:      true,
		StatusVerified:    true,
		StatusInvalidated: true,
		StatusSuperseded:  true,
	},
}

// IsLegalTransition reports whether moving a memory directly from status
// "from" to status "to" is permitted by the lifecycle graph. It is a pure
// function over the table above — no DB access — so it can be unit tested
// in isolation and reused by TransitionStatus.
func IsLegalTransition(from, to Status) bool {
	return legalTransitions[from][to]
}

// Transition returns an error if moving from "from" to "to" is not a legal
// lifecycle transition, or nil if it is legal. It does not perform any
// persistence — see Store.TransitionStatus for the DB-backed version.
func Transition(from, to Status) error {
	if !IsLegalTransition(from, to) {
		return fmt.Errorf("memory: illegal transition from %q to %q", from, to)
	}
	return nil
}

// AutomaticRetrievalEligible reports whether memories in status s should be
// included in default automatic retrieval, per §9 ("Default automatic
// retrieval should include only: verified + active") and §53 ("disputed
// knowledge is excluded from normal automatic retrieval"). Only
// StatusVerified and StatusActive are eligible; candidate remains
// explicitly searchable (per §9, "Candidates should remain searchable but
// should not automatically influence agents") but is excluded here along
// with every other non-authoritative or retired status.
//
// This helper is not wired into any retrieval query — that infrastructure
// is built separately (mom-bbw.12).
func (s Status) AutomaticRetrievalEligible() bool {
	switch s {
	case StatusVerified, StatusActive:
		return true
	default:
		return false
	}
}
