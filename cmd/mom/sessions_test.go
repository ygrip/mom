// sessions_test.go covers "mom sessions" and "mom workstreams" (mom-zd5),
// exercised through the real Cobra command tree exactly like cli_test.go's
// other commands. Neither command has a CLI path to create the rows it
// lists (sessions come from hooks/daemon registration, workstreams have no
// "mom workstream create"), so these tests seed data directly against the
// same on-disk DB the CLI opens via openDB(), then assert on the CLI's
// rendered output.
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

// openTestDB opens (and migrates) the same on-disk database the CLI under
// test would open via openDB(), for directly seeding rows a command has no
// CLI-level way to create.
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("resolve mom paths: %v", err)
	}
	sqlDB, err := db.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	if err := db.Migrate(sqlDB, paths.DBPath); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	return sqlDB
}

func TestSessions_EmptyProject_PrintsNoSessionsMessage(t *testing.T) {
	setupCLIEnv(t)

	stdout, stderr, err := runMom(t, "sessions")
	if err != nil {
		t.Fatalf("mom sessions: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "No sessions recorded") {
		t.Errorf("mom sessions (empty project): stdout = %q, want a no-sessions message", stdout)
	}
}

func TestSessions_ListsForCurrentProjectOnly(t *testing.T) {
	setupCLIEnv(t)
	projectA := currentTestProjectKey(t)

	sqlDB := openTestDB(t)
	sessions := project.NewSessionStore(sqlDB)
	ctx := context.Background()
	if err := sessions.StartSession(ctx, "sess-a1", "claude", projectA, "main"); err != nil {
		t.Fatalf("StartSession(sess-a1): %v", err)
	}
	if err := sessions.StartSession(ctx, "sess-a2", "codex", projectA, "feature"); err != nil {
		t.Fatalf("StartSession(sess-a2): %v", err)
	}

	stdout, stderr, err := runMom(t, "sessions")
	if err != nil {
		t.Fatalf("mom sessions: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "sess-a1") || !strings.Contains(stdout, "sess-a2") {
		t.Fatalf("mom sessions: stdout = %q, want both sess-a1 and sess-a2", stdout)
	}

	// A second, unrelated project must see none of projectA's sessions.
	otherRepo := t.TempDir()
	runGit(t, otherRepo, "init")
	runGit(t, otherRepo, "-c", "user.email=mom-test@example.com", "-c", "user.name=mom-test",
		"commit", "--allow-empty", "-m", "init")

	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	if err := os.Chdir(otherRepo); err != nil {
		t.Fatalf("os.Chdir(%q): %v", otherRepo, err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(origDir); err != nil {
			t.Fatalf("restore cwd to %q: %v", origDir, err)
		}
	})

	projectB := currentTestProjectKey(t)
	if projectB == projectA {
		t.Fatalf("test setup: expected a distinct project key for the second repo, got the same %q for both", projectA)
	}

	otherStdout, stderr, err := runMom(t, "sessions")
	if err != nil {
		t.Fatalf("mom sessions (other project): unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(otherStdout, "No sessions recorded") {
		t.Errorf("mom sessions (other project): stdout = %q, want a no-sessions message (projectA's sessions must not leak)", otherStdout)
	}
}

func TestWorkstreams_EmptyProject_PrintsNoWorkstreamsMessage(t *testing.T) {
	setupCLIEnv(t)

	stdout, stderr, err := runMom(t, "workstreams")
	if err != nil {
		t.Fatalf("mom workstreams: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "No workstreams") {
		t.Errorf("mom workstreams (empty project): stdout = %q, want a no-workstreams message", stdout)
	}
}

func TestWorkstreams_ListsForCurrentProject(t *testing.T) {
	setupCLIEnv(t)
	projectA := currentTestProjectKey(t)

	sqlDB := openTestDB(t)
	store := workstream.NewStore(sqlDB)
	ctx := context.Background()
	w := &workstream.Workstream{
		ProjectID: projectA,
		Status:    workstream.StatusActive,
	}
	w.Branch.String, w.Branch.Valid = "main", true
	w.Goal.String, w.Goal.Valid = "ship the thing", true
	if err := store.Create(ctx, w); err != nil {
		t.Fatalf("workstream Create: %v", err)
	}

	stdout, stderr, err := runMom(t, "workstreams")
	if err != nil {
		t.Fatalf("mom workstreams: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, w.ID) {
		t.Errorf("mom workstreams: stdout = %q, want workstream id %q", stdout, w.ID)
	}
	if !strings.Contains(stdout, "ship the thing") {
		t.Errorf("mom workstreams: stdout = %q, want goal %q", stdout, "ship the thing")
	}
}
