package workstream

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"mom/internal/memory"
)

// seedDecision creates a verified decision-type memory scoped to
// workstreamID via memory.Store.Create directly (mirroring how other
// internal-package tests seed memories without going through the CLI).
func seedDecision(t *testing.T, sqlDB *sql.DB, id, projectID, workstreamID string) {
	t.Helper()
	err := memory.NewStore(sqlDB).Create(context.Background(), &memory.Memory{
		ID:           id,
		Type:         memory.TypeDecision,
		Status:       memory.StatusVerified,
		ProjectID:    sql.NullString{String: projectID, Valid: true},
		WorkstreamID: sql.NullString{String: workstreamID, Valid: true},
		Title:        "decision " + id,
		Summary:      "decision " + id + " summary",
	})
	if err != nil {
		t.Fatalf("seed decision %s: %v", id, err)
	}
}

// TestBuildHandoff_ReproducibleFromStoredStateAlone proves the core
// acceptance criterion: calling BuildHandoff twice against the same stored
// state produces byte-identical output, and every §55 field (goal, done,
// decisions, outstanding) is populated purely from durable rows, not from
// any in-process cache.
func TestBuildHandoff_ReproducibleFromStoredStateAlone(t *testing.T) {
	sqlDB := newTestDB(t)
	ctx := context.Background()

	ws := &Workstream{
		ProjectID:    "github.com/ygrip/testara",
		Branch:       sql.NullString{String: "selenium-grid", Valid: true},
		Goal:         sql.NullString{String: "Enable remote Selenium Grid support.", Valid: true},
		CurrentState: sql.NullString{String: "- configuration loading verified\n- DriverFactory ordering issue identified", Valid: true},
		NextAction:   sql.NullString{String: "- capability forwarding\n- Grid integration test", Valid: true},
		Status:       StatusActive,
	}
	if err := NewStore(sqlDB).Create(ctx, ws); err != nil {
		t.Fatalf("Create workstream: %v", err)
	}
	seedDecision(t, sqlDB, "D041", ws.ProjectID, ws.ID)

	h1, err := BuildHandoff(ctx, sqlDB, ws.ProjectID, "selenium-grid")
	if err != nil {
		t.Fatalf("BuildHandoff (1st): %v", err)
	}
	h2, err := BuildHandoff(ctx, sqlDB, ws.ProjectID, "selenium-grid")
	if err != nil {
		t.Fatalf("BuildHandoff (2nd): %v", err)
	}

	out1, out2 := h1.Format(), h2.Format()
	if out1 != out2 {
		t.Fatalf("BuildHandoff not reproducible:\n--- 1st ---\n%s\n--- 2nd ---\n%s", out1, out2)
	}

	for _, want := range []string{
		"Project: github.com/ygrip/testara",
		"Workstream: selenium-grid",
		"Goal:\nEnable remote Selenium Grid support.",
		"Done:\n- configuration loading verified",
		"Relevant decisions:\n- D041",
		"Outstanding:\n- capability forwarding",
	} {
		if !strings.Contains(out1, want) {
			t.Errorf("Format() missing %q; got:\n%s", want, out1)
		}
	}
	if strings.Contains(out1, "decision D041 summary") {
		t.Errorf("Format() leaked the decision's body/summary instead of referencing it by id alone; got:\n%s", out1)
	}
}

// TestBuildHandoff_NoActiveWorkstream_MinimalNotAnError proves a
// project/branch with no active workstream (the normal "nothing in
// progress yet" case) produces a minimal, non-error handoff rather than
// failing.
func TestBuildHandoff_NoActiveWorkstream_MinimalNotAnError(t *testing.T) {
	sqlDB := newTestDB(t)

	h, err := BuildHandoff(context.Background(), sqlDB, "github.com/ygrip/other", "main")
	if err != nil {
		t.Fatalf("BuildHandoff: unexpected error: %v", err)
	}
	if h.HasActive {
		t.Fatalf("HasActive = true, want false for a project/branch with no workstream")
	}

	out := h.Format()
	if !strings.Contains(out, "Project: github.com/ygrip/other") {
		t.Errorf("Format() missing project line; got:\n%s", out)
	}
	if !strings.Contains(out, "No active workstream.") {
		t.Errorf("Format() missing no-active-workstream note; got:\n%s", out)
	}
}

// TestBuildHandoff_OnlyVerifiedOrActiveDecisionsIncluded proves a candidate
// (unpromoted) decision memory scoped to the workstream is excluded from
// the handoff's decision list, matching the memory lifecycle's
// candidate-is-private-until-promoted rule (mom-n2k.3).
func TestBuildHandoff_OnlyVerifiedOrActiveDecisionsIncluded(t *testing.T) {
	sqlDB := newTestDB(t)
	ctx := context.Background()

	ws := &Workstream{
		ProjectID: "github.com/ygrip/testara",
		Branch:    sql.NullString{String: "selenium-grid", Valid: true},
		Status:    StatusActive,
	}
	if err := NewStore(sqlDB).Create(ctx, ws); err != nil {
		t.Fatalf("Create workstream: %v", err)
	}
	seedDecision(t, sqlDB, "D041", ws.ProjectID, ws.ID)

	if err := memory.NewStore(sqlDB).Create(ctx, &memory.Memory{
		ID:           "D999",
		Type:         memory.TypeDecision,
		Status:       memory.StatusCandidate,
		ProjectID:    sql.NullString{String: ws.ProjectID, Valid: true},
		WorkstreamID: sql.NullString{String: ws.ID, Valid: true},
		Title:        "unpromoted candidate decision",
		Summary:      "should not appear in handoff",
	}); err != nil {
		t.Fatalf("seed candidate decision: %v", err)
	}

	h, err := BuildHandoff(ctx, sqlDB, ws.ProjectID, "selenium-grid")
	if err != nil {
		t.Fatalf("BuildHandoff: %v", err)
	}

	if len(h.Decisions) != 1 || h.Decisions[0] != "D041" {
		t.Fatalf("Decisions = %v, want exactly [D041] (candidate D999 excluded)", h.Decisions)
	}
}

// TestBuildHandoff_NeverListsAnotherProjectsDecision proves a handoff stays
// inside its project: a decision that carries this workstream's id but names
// a different project is not this project's decision and must not be listed,
// while one that names no project (nothing to contradict) still is.
func TestBuildHandoff_NeverListsAnotherProjectsDecision(t *testing.T) {
	sqlDB := newTestDB(t)
	ctx := context.Background()

	ws := &Workstream{
		ProjectID: "github.com/sample-org/project-alpha",
		Branch:    sql.NullString{String: "feature/x", Valid: true},
		Status:    StatusActive,
	}
	if err := NewStore(sqlDB).Create(ctx, ws); err != nil {
		t.Fatalf("Create workstream: %v", err)
	}
	seedDecision(t, sqlDB, "D-OWN", ws.ProjectID, ws.ID)
	seedDecision(t, sqlDB, "D-OTHER", "github.com/sample-org/project-beta", ws.ID)
	if err := memory.NewStore(sqlDB).Create(ctx, &memory.Memory{
		ID: "D-NOPROJECT", Type: memory.TypeDecision, Status: memory.StatusVerified,
		WorkstreamID: sql.NullString{String: ws.ID, Valid: true},
		Title:        "decision with no project", Summary: "names only its workstream",
	}); err != nil {
		t.Fatalf("seed project-less decision: %v", err)
	}

	h, err := BuildHandoff(ctx, sqlDB, ws.ProjectID, "feature/x")
	if err != nil {
		t.Fatalf("BuildHandoff: %v", err)
	}
	got := strings.Join(h.Decisions, ",")
	if got != "D-NOPROJECT,D-OWN" && got != "D-OWN,D-NOPROJECT" {
		t.Fatalf("Decisions = [%s], want D-OWN and D-NOPROJECT but never D-OTHER", got)
	}
	if strings.Contains(got, "D-OTHER") {
		t.Fatalf("handoff for %s listed %s, a decision of another project", ws.ProjectID, "D-OTHER")
	}
}
