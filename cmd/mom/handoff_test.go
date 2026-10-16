// handoff_test.go covers bd task mom-n2k.2 ("mom handoff"), exercised
// through the real Cobra command tree exactly like cli_test.go's other
// commands.
package main

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"mom/internal/config"
	"mom/internal/db"
	"mom/internal/project"
	"mom/internal/workstream"
)

// currentTestBranch resolves the current git branch name for the test's
// working directory (setupCLIEnv already chdir'd into a throwaway repo),
// rather than hardcoding "main"/"master" — the default branch name
// git-init picks depends on the test machine's global config.
func currentTestBranch(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	branch, err := project.CurrentBranch(cwd)
	if err != nil {
		t.Fatalf("project.CurrentBranch: %v", err)
	}
	return branch
}

// seedTestWorkstream creates an active workstream row directly (there is
// no "mom workstream create" CLI command yet), on the current test
// project/branch, and returns its id so a test can attach decision
// memories to it via "mom remember --workstream".
func seedTestWorkstream(t *testing.T, projectKey, branch string) string {
	t.Helper()

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("resolve mom paths: %v", err)
	}
	sqlDB, err := db.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()
	if err := db.Migrate(sqlDB, paths.DBPath); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}

	ws := &workstream.Workstream{
		ProjectID:    projectKey,
		Branch:       sql.NullString{String: branch, Valid: true},
		Goal:         sql.NullString{String: "Enable remote Selenium Grid support.", Valid: true},
		CurrentState: sql.NullString{String: "- configuration loading verified\n- DriverFactory ordering issue identified", Valid: true},
		NextAction:   sql.NullString{String: "- capability forwarding\n- Grid integration test", Valid: true},
		Status:       workstream.StatusActive,
	}
	if err := workstream.NewStore(sqlDB).Create(context.Background(), ws); err != nil {
		t.Fatalf("create workstream: %v", err)
	}
	return ws.ID
}

// TestHandoff_NoWorkstream_MinimalOutput proves "mom handoff" works
// against a freshly migrated, empty database (no workstream ever created)
// with no error, matching this package's other empty-DB conventions.
func TestHandoff_NoWorkstream_MinimalOutput(t *testing.T) {
	setupCLIEnv(t)
	projectKey := currentTestProjectKey(t)

	stdout, stderr, err := runMom(t, "handoff")
	if err != nil {
		t.Fatalf("mom handoff: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "Project: "+projectKey) {
		t.Errorf("mom handoff: stdout missing project line; got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "No active workstream.") {
		t.Errorf("mom handoff: stdout missing no-active-workstream note; got:\n%s", stdout)
	}
}

// TestHandoff_NonGitDirectory_NoActiveWorkstream proves "mom handoff" works
// from a directory with no Git ancestry: project.CurrentBranch fails there
// (no HEAD to resolve), and handoff.go must treat that as an absent branch
// rather than a hard error, mirroring workstreamset.go's identical
// treatment of the same call. Regression test for "detect current branch:
// ... not a git repository" when running mom outside any Git repo.
func TestHandoff_NonGitDirectory_NoActiveWorkstream(t *testing.T) {
	setupNonGitCLIEnv(t)

	stdout, stderr, err := runMom(t, "handoff")
	if err != nil {
		t.Fatalf("mom handoff outside Git: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "No active workstream.") {
		t.Errorf("mom handoff outside Git: stdout missing no-active-workstream note; got:\n%s", stdout)
	}
}

// TestHandoff_ActiveWorkstreamWithDecision_MatchesStoredState proves the
// §55 acceptance criteria end to end via the real CLI: handoff output
// reflects an active workstream's goal/done/outstanding plus a decision
// referenced by id only (never its body/summary text), and reproduces
// identically on a second invocation.
func TestHandoff_ActiveWorkstreamWithDecision_MatchesStoredState(t *testing.T) {
	setupCLIEnv(t)
	projectKey := currentTestProjectKey(t)
	branch := currentTestBranch(t)

	wsID := seedTestWorkstream(t, projectKey, branch)

	if _, stderr, err := runMom(t, "remember",
		"--id", "D041",
		"--type", "decision",
		"--title", "resolve driver strategy before browser construction",
		"--summary", "avoids constructing the browser before the driver strategy is known",
		"--status", "active",
		"--confidence", "verified",
		"--importance", "high",
		"--workstream", wsID,
	); err != nil {
		t.Fatalf("mom remember: unexpected error: %v (stderr=%q)", err, stderr)
	}

	first, stderr, err := runMom(t, "handoff")
	if err != nil {
		t.Fatalf("mom handoff: unexpected error: %v (stderr=%q)", err, stderr)
	}

	for _, want := range []string{
		"Project: " + projectKey,
		"Workstream: " + branch,
		"Goal:\nEnable remote Selenium Grid support.",
		"Done:\n- configuration loading verified",
		"Relevant decisions:\n- D041",
		"Outstanding:\n- capability forwarding",
	} {
		if !strings.Contains(first, want) {
			t.Errorf("mom handoff: stdout missing %q; got:\n%s", want, first)
		}
	}
	if strings.Contains(first, "avoids constructing the browser") {
		t.Errorf("mom handoff: stdout leaked the decision's summary instead of referencing it by id alone; got:\n%s", first)
	}

	second, stderr, err := runMom(t, "handoff")
	if err != nil {
		t.Fatalf("mom handoff (2nd run): unexpected error: %v (stderr=%q)", err, stderr)
	}
	if first != second {
		t.Fatalf("mom handoff not reproducible from stored state alone:\n--- 1st ---\n%s\n--- 2nd ---\n%s", first, second)
	}
}
