package daemon

import (
	"context"
	"testing"

	"mom/internal/memory"
)

// TestDispatch_CandidateMemory_NeverInAutomaticContext proves mom-n2k.3's
// acceptance criteria ("Scratch written by session A never appears in
// session B's automatic context; promotion is the only path to shared
// visibility", MOM_IMPLEMENTATION_PLAN_v2.md §50/§51/§54) against the real
// dispatchContext path, not just the internal/retrieval unit level
// (TestRetrieveEligible_CandidateExcluded, TestRank_CandidateStatusHardExcluded).
//
// The mechanism already exists and needs no new code: a candidate-status
// memory is universally excluded from automatic retrieval by
// memory.Status.AutomaticRetrievalEligible + Rank's statusScore zeroing +
// RetrieveEligible's defense-in-depth zero-score filter (internal/retrieval/
// exclude.go) — regardless of which session created it or which session is
// requesting context. This is a stronger guarantee than mere per-session
// scoping: no session, not even the creator's own, ever sees a candidate in
// automatic context. There is therefore no session_id column on `memories`
// and none is needed — privacy here is universal-until-promoted, not
// session-keyed, and dispatchContext never threads req.Session into the
// retrieval query at all.
func TestDispatch_CandidateMemory_NeverInAutomaticContext(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	store := memory.NewStore(sqlDB)

	const term = "flywheelhypothesis"
	m := &memory.Memory{
		ID:      "D020",
		Type:    memory.TypeDecision,
		Status:  memory.StatusCandidate,
		Title:   term + " " + term,
		Summary: term + " " + term + " summary",
	}
	if err := store.Create(context.Background(), m); err != nil {
		t.Fatalf("seed candidate memory: %v", err)
	}

	contextFor := func(session string) Response {
		t.Helper()
		return Dispatch(context.Background(), sqlDB, cfg, Request{
			Version: CurrentVersion,
			Action:  ActionContext,
			Session: session,
			Prompt:  term,
		})
	}

	// Neither the creating session ("sess-A") nor a different session
	// ("sess-B") should ever see the candidate in automatic context.
	for _, session := range []string{"sess-A", "sess-B"} {
		resp := contextFor(session)
		if resp.Error != nil {
			t.Fatalf("Dispatch(context, session=%s): unexpected error %+v", session, resp.Error)
		}
		if len(resp.Memories) != 0 {
			t.Errorf("Dispatch(context, session=%s): want no memories (candidate excluded), got %+v", session, resp.Memories)
		}
	}

	// Promote to verified: this is the only path to shared visibility.
	if err := store.TransitionStatus(context.Background(), "D020", memory.StatusVerified); err != nil {
		t.Fatalf("promote D020 to verified: %v", err)
	}

	// Now both sessions — the original creator and the other one — see it,
	// per normal scope rules, with no special-casing by session.
	for _, session := range []string{"sess-A", "sess-B"} {
		resp := contextFor(session)
		if resp.Error != nil {
			t.Fatalf("Dispatch(context, session=%s) after promotion: unexpected error %+v", session, resp.Error)
		}
		if len(resp.Memories) != 1 || resp.Memories[0] != "D020" {
			t.Errorf("Dispatch(context, session=%s) after promotion: want [D020], got %+v", session, resp.Memories)
		}
	}
}
