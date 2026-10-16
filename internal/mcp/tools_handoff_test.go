package mcp

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"mom/internal/memory"
	"mom/internal/workstream"
)

// seedHandoffState creates one active workstream with a verified decision
// scoped to it, mirroring internal/workstream/handoff_test.go's own seeding
// so this file's parity test and that package's reproducibility test are
// proving the same fixture through two different entry points.
func seedHandoffState(t *testing.T, sqlDB *sql.DB, projectID, branch string) {
	t.Helper()
	ctx := context.Background()

	ws := &workstream.Workstream{
		ProjectID:    projectID,
		Branch:       sql.NullString{String: branch, Valid: true},
		Goal:         sql.NullString{String: "Enable remote Selenium Grid support.", Valid: true},
		CurrentState: sql.NullString{String: "- configuration loading verified", Valid: true},
		NextAction:   sql.NullString{String: "- capability forwarding", Valid: true},
		Status:       workstream.StatusActive,
	}
	if err := workstream.NewStore(sqlDB).Create(ctx, ws); err != nil {
		t.Fatalf("create workstream: %v", err)
	}
	if err := memory.NewStore(sqlDB).Create(ctx, &memory.Memory{
		ID:           "D041",
		Type:         memory.TypeDecision,
		Status:       memory.StatusVerified,
		ProjectID:    sql.NullString{String: projectID, Valid: true},
		WorkstreamID: sql.NullString{String: ws.ID, Valid: true},
		Title:        "decision D041",
		Summary:      "decision D041 summary",
	}); err != nil {
		t.Fatalf("seed decision: %v", err)
	}
}

// TestMomHandoff_MatchesWorkstreamBuildHandoffDirectly proves mom-5w5.5's
// core acceptance criterion — "MCP handoff output matches the CLI handoff
// for the same state; no duplicated storage introduced" — as strongly as
// possible: it asserts the MCP tool's rendered text is byte-identical to
// calling internal/workstream.BuildHandoff/Format directly against the
// same DB, which is exactly what `mom handoff` (cmd/mom/handoff.go) does.
// Since both surfaces call the same function, this is a structural proof,
// not just an output comparison that could coincidentally match.
func TestMomHandoff_MatchesWorkstreamBuildHandoffDirectly(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)
	const projectID = "github.com/ygrip/testara"
	const branch = "selenium-grid"
	seedHandoffState(t, sqlDB, projectID, branch)

	want, err := workstream.BuildHandoff(context.Background(), sqlDB, projectID, branch)
	if err != nil {
		t.Fatalf("BuildHandoff: %v", err)
	}
	wantText := want.Format()

	line := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_handoff","arguments":{"project":%q,"branch":%q}}}`, projectID, branch)
	result := runOne(t, socketPath, line)
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_handoff returned a tool error: %v", firstContentText(t, result))
	}
	got := firstContentText(t, result)

	if got != wantText {
		t.Fatalf("mom_handoff output does not match workstream.BuildHandoff directly:\n--- MCP ---\n%s\n--- direct ---\n%s", got, wantText)
	}
	if !strings.Contains(got, "Relevant decisions:\n- D041") {
		t.Errorf("mom_handoff output missing expected decision reference; got:\n%s", got)
	}
}

// TestMomHandoff_NoActiveWorkstream_MinimalNotAnError proves the
// project-only, no-branch-given / no-active-workstream case renders a
// minimal handoff rather than a tool error.
func TestMomHandoff_NoActiveWorkstream_MinimalNotAnError(t *testing.T) {
	socketPath, _ := startTestDaemon(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_handoff","arguments":{"project":"github.com/ygrip/other"}}}`
	result := runOne(t, socketPath, line)
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_handoff returned a tool error for the no-workstream case: %v", firstContentText(t, result))
	}
	got := firstContentText(t, result)

	if !strings.Contains(got, "Project: github.com/ygrip/other") {
		t.Errorf("mom_handoff output missing project line; got:\n%s", got)
	}
	if !strings.Contains(got, "No active workstream.") {
		t.Errorf("mom_handoff output missing no-active-workstream note; got:\n%s", got)
	}
}

// TestMomHandoff_ProjectDefaultsToCWD proves an omitted "project" argument
// falls back to the project detected from "dir" (mirroring
// TestMomTools_DirArg_OverridesProcessCWD's proof for the other tools) —
// the replacement for mom_handoff's former hard requirement that the
// caller always name a project explicitly.
func TestMomHandoff_ProjectDefaultsToCWD(t *testing.T) {
	socketPath, _ := startTestDaemon(t)

	repo := t.TempDir()
	runGitMCP(t, repo, "init")
	runGitMCP(t, repo, "remote", "add", "origin", "https://github.com/acme/mom-handoff-cwd-test.git")
	const wantProject = "github.com/acme/mom-handoff-cwd-test"

	// Seed an active workstream for the directory-detected project via
	// mom_workstream_set, exactly as a prior session would have. Branch is
	// explicit on both calls here — branch auto-detection from cwd is out
	// of scope for this change (only the project fallback is being added),
	// so it must not be relied on for this test to pass.
	const branch = "main"
	wsLine := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_workstream_set","arguments":{` +
		`"goal":"handoff cwd default proof","dir":"` + repo + `","branch":"` + branch + `"}}}`
	wsResult := runOne(t, socketPath, wsLine)
	if isErr, _ := wsResult["isError"].(bool); isErr {
		t.Fatalf("mom_workstream_set with dir unexpectedly errored: %s", firstContentText(t, wsResult))
	}

	// mom_handoff with "dir" but no "project" must resolve the same
	// project and return that workstream's goal.
	handoffLine := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_handoff","arguments":{"dir":"` + repo + `","branch":"` + branch + `"}}}`
	handoffResult := runOne(t, socketPath, handoffLine)
	if isErr, _ := handoffResult["isError"].(bool); isErr {
		t.Fatalf("mom_handoff with dir (no project) unexpectedly errored: %s", firstContentText(t, handoffResult))
	}
	text := firstContentText(t, handoffResult)
	if !strings.Contains(text, wantProject) {
		t.Errorf("mom_handoff output = %q, want it to name the cwd-detected project %s", text, wantProject)
	}
	if !strings.Contains(text, "handoff cwd default proof") {
		t.Errorf("mom_handoff output = %q, want it to contain the seeded workstream's goal", text)
	}
}

// TestMomHandoff_NoProjectNoCWDMatch_IsCleanError proves that when neither
// "project" nor cwd-based detection can name a project, mom_handoff still
// fails cleanly at the tool-call level rather than crashing — and that this
// now happens via a real daemon round-trip (dispatchHandoff's own
// detectScope failure), not the client-side short-circuit the previous
// "project is required" check used to perform before ever reaching the
// daemon.
func TestMomHandoff_NoProjectNoCWDMatch_IsCleanError(t *testing.T) {
	socketPath, _ := startTestDaemon(t)

	// A directory that does not exist on disk: git cannot even chdir into
	// it, so DetectProjectKeyWithFallback's local-path/local-repo fallbacks
	// (which require a real, statable directory) cannot resolve it either
	// — unlike a plain *existing* non-git directory, which resolves
	// cleanly to a new "localpath:" project.
	unresolvable := filepath.Join(t.TempDir(), "does-not-exist")

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_handoff","arguments":{"dir":"` + unresolvable + `"}}}`
	result := runOne(t, socketPath, line)
	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("isError = %v, want true (no project, unresolvable cwd)", result["isError"])
	}
	text := firstContentText(t, result)
	if strings.Contains(text, "unreachable") {
		t.Errorf("error text = %q, want a real daemon round-trip error, not a daemon-unreachable/client-side short-circuit", text)
	}
	if !strings.Contains(text, "detect project") {
		t.Errorf("error text = %q, want dispatchHandoff's detectScope failure message (from internal/daemon/dispatch.go)", text)
	}
}
