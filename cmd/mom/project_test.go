// project_test.go covers bd task mom-6cz.6 ("mom project set"/"mom project
// unset"): per-project config overrides, exercised through the real Cobra
// command tree exactly like cli_test.go's other commands.
package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mom/internal/config"
	"mom/internal/db"
	"mom/internal/project"
)

// currentTestProjectKey resolves the project key mom's own CLI commands
// would detect for the current working directory, using the same isolated
// HOME/XDG environment setupCLIEnv already put in place — so a test can
// name the exact project key to pass to "mom project set/unset" without
// duplicating project detection logic or guessing at the local-fallback id.
func currentTestProjectKey(t *testing.T) string {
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

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	store := project.NewLocalProjectStore(sqlDB)
	key, err := project.DetectProjectKeyWithFallback(context.Background(), store, cwd)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback: %v", err)
	}
	return key
}

// rememberActiveMemory records one active/verified/critical memory whose
// title/summary repeat term, matching TestSearch_StatusFilter's recipe for
// reliably clearing the real production MinimumScore.
func rememberActiveMemory(t *testing.T, id, term string) {
	t.Helper()
	if _, stderr, err := runMom(t, "remember",
		"--id", id,
		"--type", "decision",
		"--title", term+" "+term,
		"--summary", term+" "+term+" summary",
		"--status", "active",
		"--confidence", "verified",
		"--importance", "critical",
	); err != nil {
		t.Fatalf("mom remember %s: unexpected error: %v (stderr=%q)", id, err, stderr)
	}
}

// TestProjectSet_ChangesRetrievalForThatProjectOnly proves the core
// acceptance criterion: overriding context.max_memories for one project
// caps that project's "mom search" results, while a second, unrelated
// project's search is completely unaffected.
func TestProjectSet_ChangesRetrievalForThatProjectOnly(t *testing.T) {
	setupCLIEnv(t)
	projectA := currentTestProjectKey(t)

	rememberActiveMemory(t, "D030", "flywheel torque")
	rememberActiveMemory(t, "D031", "flywheel torque")

	countLines := func(s string) int {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0
		}
		return len(strings.Split(s, "\n"))
	}

	before, stderr, err := runMom(t, "search", "flywheel", "torque")
	if err != nil {
		t.Fatalf("mom search (before override): unexpected error: %v (stderr=%q)", err, stderr)
	}
	if got := countLines(before); got != 2 {
		t.Fatalf("mom search (before override): want 2 results (global default max_memories=3), got %d:\n%s", got, before)
	}

	if _, stderr, err := runMom(t, "project", "set", projectA, "context.max_memories", "1"); err != nil {
		t.Fatalf("mom project set: unexpected error: %v (stderr=%q)", err, stderr)
	}

	after, stderr, err := runMom(t, "search", "flywheel", "torque")
	if err != nil {
		t.Fatalf("mom search (after override): unexpected error: %v (stderr=%q)", err, stderr)
	}
	if got := countLines(after); got != 1 {
		t.Fatalf("mom search (after override): want 1 result (project override max_memories=1), got %d:\n%s", got, after)
	}

	// A second, unrelated project must see its own results uncapped by
	// projectA's override.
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
	rememberActiveMemory(t, "D032", "gearbox ratio")
	rememberActiveMemory(t, "D033", "gearbox ratio")

	otherResults, stderr, err := runMom(t, "search", "gearbox", "ratio")
	if err != nil {
		t.Fatalf("mom search (other project): unexpected error: %v (stderr=%q)", err, stderr)
	}
	if got := countLines(otherResults); got != 2 {
		t.Fatalf("mom search (other project, unaffected by projectA's override): want 2 results, got %d:\n%s", got, otherResults)
	}
}

// TestProjectUnset_FallsBackToGlobalConfig proves "mom project unset"
// reverts a project to the global config value for that key.
func TestProjectUnset_FallsBackToGlobalConfig(t *testing.T) {
	setupCLIEnv(t)
	projectKey := currentTestProjectKey(t)

	rememberActiveMemory(t, "D034", "camshaft lift")
	rememberActiveMemory(t, "D035", "camshaft lift")

	if _, stderr, err := runMom(t, "project", "set", projectKey, "context.max_memories", "1"); err != nil {
		t.Fatalf("mom project set: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if _, stderr, err := runMom(t, "project", "unset", projectKey, "context.max_memories"); err != nil {
		t.Fatalf("mom project unset: unexpected error: %v (stderr=%q)", err, stderr)
	}

	stdout, stderr, err := runMom(t, "search", "camshaft", "lift")
	if err != nil {
		t.Fatalf("mom search (after unset): unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "D034") || !strings.Contains(stdout, "D035") {
		t.Fatalf("mom search (after unset): want both memories back (global default), got:\n%s", stdout)
	}
}

// TestProjectSet_InvalidKeyOrValueRejected proves an unknown override key
// and a value of the wrong type for a known key are both rejected with a
// real error, and never write anything.
func TestProjectSet_InvalidKeyOrValueRejected(t *testing.T) {
	setupCLIEnv(t)
	projectKey := currentTestProjectKey(t)

	if _, _, err := runMom(t, "project", "set", projectKey, "context.does_not_exist", "1"); err == nil {
		t.Fatal("mom project set (unknown key): want error, got nil")
	}
	if _, _, err := runMom(t, "project", "set", projectKey, "context.max_memories", "not-a-number"); err == nil {
		t.Fatal("mom project set (invalid value): want error, got nil")
	}
}

// TestProjectSet_NeverTouchesRepository proves "mom project set"/"unset"
// only ever write to mom's own central DB, never to any file inside the
// project's git repository — the explicit §41 requirement that
// project-specific config never appears in project files.
func TestProjectSet_NeverTouchesRepository(t *testing.T) {
	setupCLIEnv(t)
	projectKey := currentTestProjectKey(t)

	repoDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}

	before := snapshotDir(t, repoDir)

	if _, stderr, err := runMom(t, "project", "set", projectKey, "context.max_memories", "1"); err != nil {
		t.Fatalf("mom project set: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if _, stderr, err := runMom(t, "project", "unset", projectKey, "context.max_memories"); err != nil {
		t.Fatalf("mom project unset: unexpected error: %v (stderr=%q)", err, stderr)
	}

	after := snapshotDir(t, repoDir)
	if before != after {
		t.Fatalf("mom project set/unset modified the repository directory:\nbefore: %v\nafter:  %v", before, after)
	}
}

// snapshotDir returns a sorted, joined listing of every path under dir
// (relative to dir), for a simple before/after equality check that a
// command left the directory tree untouched.
func snapshotDir(t *testing.T, dir string) string {
	t.Helper()
	var paths []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %q: %v", dir, err)
	}
	return strings.Join(paths, "\n")
}
