// workstreamset_test.go covers the workstream writer.
//
// The bug being fixed was structural rather than behavioral: every reader
// of the workstreams table shipped and worked, and nothing ever wrote a
// row, so mom_handoff had returned "no active workstream" for its entire
// existence. The end-to-end test at the bottom is the one that matters —
// it asserts a handoff actually carries what was recorded.
package daemon

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"mom/internal/workstream"
)

func strPtr(s string) *string { return &s }

// setWorkstream issues an ActionWorkstreamSet request and fails on error.
func setWorkstream(t *testing.T, sqlDB *sql.DB, in *WorkstreamRequest) Response {
	t.Helper()
	resp := Dispatch(context.Background(), sqlDB, testConfig(), Request{
		Version:       CurrentVersion,
		Action:        ActionWorkstreamSet,
		WorkstreamSet: in,
	})
	if resp.Error != nil {
		t.Fatalf("workstream_set: unexpected error %+v", resp.Error)
	}
	return resp
}

// TestWorkstreamSet_CreatesThenUpdatesSameWorkstream proves a second call
// for the same project and branch updates the existing workstream rather
// than starting a competing one — otherwise FindActiveByBranch would have
// several actives to choose between and handoffs would flap.
func TestWorkstreamSet_CreatesThenUpdatesSameWorkstream(t *testing.T) {
	sqlDB := newTestDB(t)
	const proj = "github.com/acme/checkout"

	first := setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main",
		Goal: strPtr("Move webhook retries to exponential backoff"),
	})
	if first.Workstream == "" {
		t.Fatal("workstream_set returned no workstream id")
	}

	second := setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main",
		NextAction: strPtr("Wire the backoff into the delivery worker"),
	})
	if second.Workstream != first.Workstream {
		t.Errorf("second call created workstream %q, want the existing %q", second.Workstream, first.Workstream)
	}

	all, err := workstream.NewStore(sqlDB).List(context.Background(), proj)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("project has %d workstreams, want exactly 1", len(all))
	}
}

// TestWorkstreamSet_OmittedFieldsAreLeftAlone is the field-patch contract:
// reporting progress must not silently erase the goal, because a caller
// that had to restate everything would restate it from memory and the
// handoff would drift from what was actually decided.
func TestWorkstreamSet_OmittedFieldsAreLeftAlone(t *testing.T) {
	sqlDB := newTestDB(t)
	const proj = "github.com/acme/checkout"

	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main",
		Goal:     strPtr("Move webhook retries to exponential backoff"),
		Blockers: strPtr("waiting on the delivery worker refactor"),
	})
	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main",
		CurrentState: strPtr("backoff helper written and unit tested"),
	})

	w, err := workstream.NewStore(sqlDB).FindActiveByBranch(context.Background(), proj, "main")
	if err != nil {
		t.Fatalf("FindActiveByBranch: %v", err)
	}
	if w.Goal.String != "Move webhook retries to exponential backoff" {
		t.Errorf("goal = %q, want it preserved across an update that did not mention it", w.Goal.String)
	}
	if w.Blockers.String != "waiting on the delivery worker refactor" {
		t.Errorf("blockers = %q, want them preserved", w.Blockers.String)
	}
	if w.CurrentState.String != "backoff helper written and unit tested" {
		t.Errorf("current_state = %q, want the newly supplied value", w.CurrentState.String)
	}
}

// TestWorkstreamSet_EmptyStringClearsField is the other half of the patch
// contract: a supplied empty value is a deliberate instruction to clear,
// which is how a caller says a blocker is resolved.
func TestWorkstreamSet_EmptyStringClearsField(t *testing.T) {
	sqlDB := newTestDB(t)
	const proj = "github.com/acme/checkout"

	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main",
		Goal: strPtr("ship it"), Blockers: strPtr("waiting on review"),
	})
	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main",
		Blockers: strPtr(""),
	})

	w, err := workstream.NewStore(sqlDB).FindActiveByBranch(context.Background(), proj, "main")
	if err != nil {
		t.Fatalf("FindActiveByBranch: %v", err)
	}
	if w.Blockers.Valid && w.Blockers.String != "" {
		t.Errorf("blockers = %q, want cleared by the explicit empty string", w.Blockers.String)
	}
	if w.Goal.String != "ship it" {
		t.Errorf("goal = %q, want untouched", w.Goal.String)
	}
}

// TestWorkstreamSet_CompletedStopsBeingHandedOff proves a terminal status
// removes the workstream from branch lookup, so a finished piece of work
// stops being offered to the next session as though it were in flight.
func TestWorkstreamSet_CompletedStopsBeingHandedOff(t *testing.T) {
	sqlDB := newTestDB(t)
	const proj = "github.com/acme/checkout"

	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", Goal: strPtr("ship it"),
	})
	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", Status: workstream.StatusCompleted,
	})

	if _, err := workstream.NewStore(sqlDB).FindActiveByBranch(context.Background(), proj, "main"); err == nil {
		t.Error("a completed workstream is still returned as the branch's active one")
	}

	// A later call starts a fresh workstream rather than reviving the
	// completed one.
	resp := setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", Goal: strPtr("next piece of work"),
	})
	w, err := workstream.NewStore(sqlDB).FindActiveByBranch(context.Background(), proj, "main")
	if err != nil {
		t.Fatalf("FindActiveByBranch after restart: %v", err)
	}
	if w.ID != resp.Workstream || w.Goal.String != "next piece of work" {
		t.Errorf("expected a fresh active workstream, got %+v", w)
	}
}

// TestWorkstreamSet_BranchesAreIndependent guards the scoping: two
// branches of the same project are two pieces of work, and one must not
// overwrite the other's handoff.
func TestWorkstreamSet_BranchesAreIndependent(t *testing.T) {
	sqlDB := newTestDB(t)
	const proj = "github.com/acme/checkout"

	setWorkstream(t, sqlDB, &WorkstreamRequest{ProjectID: proj, Branch: "main", Goal: strPtr("main work")})
	setWorkstream(t, sqlDB, &WorkstreamRequest{ProjectID: proj, Branch: "feature-x", Goal: strPtr("feature work")})

	store := workstream.NewStore(sqlDB)
	main, err := store.FindActiveByBranch(context.Background(), proj, "main")
	if err != nil {
		t.Fatalf("FindActiveByBranch(main): %v", err)
	}
	feature, err := store.FindActiveByBranch(context.Background(), proj, "feature-x")
	if err != nil {
		t.Fatalf("FindActiveByBranch(feature-x): %v", err)
	}
	if main.ID == feature.ID {
		t.Fatal("both branches resolved to the same workstream")
	}
	if main.Goal.String != "main work" || feature.Goal.String != "feature work" {
		t.Errorf("branch goals crossed: main=%q feature=%q", main.Goal.String, feature.Goal.String)
	}
}

// TestWorkstreamSet_NoFieldsIsRejected keeps a content-free call from
// quietly creating an empty workstream, which would then be handed off as
// though work were in flight.
func TestWorkstreamSet_NoFieldsIsRejected(t *testing.T) {
	sqlDB := newTestDB(t)
	resp := Dispatch(context.Background(), sqlDB, testConfig(), Request{
		Version:       CurrentVersion,
		Action:        ActionWorkstreamSet,
		WorkstreamSet: &WorkstreamRequest{ProjectID: "github.com/acme/checkout", Branch: "main"},
	})
	if resp.Error == nil {
		t.Fatal("a workstream_set with no fields was accepted")
	}
}

// TestWorkstreamSet_CompletedWorkstream_GoalCarriesForwardWhenOmitted proves
// that completing a workstream does not lose its goal: the very next
// workstream_set call for the same branch, if it omits goal, gets the prior
// completed workstream's goal rather than starting blank.
func TestWorkstreamSet_CompletedWorkstream_GoalCarriesForwardWhenOmitted(t *testing.T) {
	sqlDB := newTestDB(t)
	const proj = "github.com/acme/checkout"

	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", Goal: strPtr("ship the checkout redesign"),
	})
	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", Status: workstream.StatusCompleted,
	})

	resp := setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", NextAction: strPtr("start the follow-up cleanup"),
	})
	if !resp.GoalCarriedForward {
		t.Error("GoalCarriedForward = false, want true when goal was omitted after a completed workstream")
	}

	w, err := workstream.NewStore(sqlDB).FindActiveByBranch(context.Background(), proj, "main")
	if err != nil {
		t.Fatalf("FindActiveByBranch: %v", err)
	}
	if w.Goal.String != "ship the checkout redesign" {
		t.Errorf("goal = %q, want it carried forward from the completed workstream", w.Goal.String)
	}
	if w.NextAction.String != "start the follow-up cleanup" {
		t.Errorf("next_action = %q, want the newly supplied value", w.NextAction.String)
	}
}

// TestWorkstreamSet_CompletedWorkstream_ExplicitGoalOverridesCarryForward
// proves an explicit goal always wins over a carried-forward one.
func TestWorkstreamSet_CompletedWorkstream_ExplicitGoalOverridesCarryForward(t *testing.T) {
	sqlDB := newTestDB(t)
	const proj = "github.com/acme/checkout"

	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", Goal: strPtr("ship the checkout redesign"),
	})
	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", Status: workstream.StatusCompleted,
	})

	resp := setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", Goal: strPtr("next quarter's checkout work"),
	})
	if resp.GoalCarriedForward {
		t.Error("GoalCarriedForward = true, want false when the caller supplied its own goal")
	}

	w, err := workstream.NewStore(sqlDB).FindActiveByBranch(context.Background(), proj, "main")
	if err != nil {
		t.Fatalf("FindActiveByBranch: %v", err)
	}
	if w.Goal.String != "next quarter's checkout work" {
		t.Errorf("goal = %q, want the explicitly supplied value, not the carried-forward one", w.Goal.String)
	}
}

// TestWorkstreamSet_CompletedWorkstream_OnlyGoalCarriesForward proves the
// carry-forward is goal-only: current_state, next_action, and blockers
// describe the finished work, not the new stretch, so a fresh workstream
// started after a completed one must not inherit them.
func TestWorkstreamSet_CompletedWorkstream_OnlyGoalCarriesForward(t *testing.T) {
	sqlDB := newTestDB(t)
	const proj = "github.com/acme/checkout"

	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main",
		Goal:         strPtr("ship the checkout redesign"),
		CurrentState: strPtr("payment step done"),
		NextAction:   strPtr("wire up shipping step"),
		Blockers:     strPtr("waiting on design sign-off"),
	})
	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", Status: workstream.StatusCompleted,
	})

	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID: proj, Branch: "main", NextAction: strPtr("kick off the follow-up"),
	})

	w, err := workstream.NewStore(sqlDB).FindActiveByBranch(context.Background(), proj, "main")
	if err != nil {
		t.Fatalf("FindActiveByBranch: %v", err)
	}
	if w.CurrentState.Valid && w.CurrentState.String != "" {
		t.Errorf("current_state = %q, want empty on the fresh workstream", w.CurrentState.String)
	}
	if w.Blockers.Valid && w.Blockers.String != "" {
		t.Errorf("blockers = %q, want empty on the fresh workstream", w.Blockers.String)
	}
	if w.NextAction.String != "kick off the follow-up" {
		t.Errorf("next_action = %q, want only the newly supplied value", w.NextAction.String)
	}
}

// TestWorkstreamSet_ThenHandoffCarriesIt is the point of the whole change:
// before a writer existed, this handoff was empty for every project on
// every branch.
func TestWorkstreamSet_ThenHandoffCarriesIt(t *testing.T) {
	sqlDB := newTestDB(t)
	const proj = "github.com/acme/checkout"

	setWorkstream(t, sqlDB, &WorkstreamRequest{
		ProjectID:    proj,
		Branch:       "main",
		Goal:         strPtr("Move webhook retries to exponential backoff"),
		CurrentState: strPtr("backoff helper written and unit tested"),
		NextAction:   strPtr("wire it into the delivery worker"),
	})

	resp := Dispatch(context.Background(), sqlDB, testConfig(), Request{
		Version: CurrentVersion,
		Action:  ActionHandoff,
		Handoff: &HandoffRequest{ProjectID: proj, Branch: "main"},
	})
	if resp.Error != nil {
		t.Fatalf("handoff: unexpected error %+v", resp.Error)
	}
	if !strings.Contains(resp.Handoff, "wire it into the delivery worker") {
		t.Errorf("handoff does not carry the recorded next action:\n%s", resp.Handoff)
	}
	if !strings.Contains(resp.Handoff, "backoff helper written and unit tested") {
		t.Errorf("handoff does not carry the recorded current state:\n%s", resp.Handoff)
	}
}
