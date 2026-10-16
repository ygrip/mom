// cli_test.go covers bd task mom-bbw.14 (Core CLI commands) with a handful
// of pragmatic, integration-style tests: each one runs the real Cobra
// command tree (newRootCmd) against a temporary HOME/XDG environment and a
// throwaway git repository, exactly the direct-to-DB path a user gets with
// no daemon running. This is deliberately not exhaustive — the underlying
// scoring/lifecycle/supersession logic already has deep coverage in
// internal/memory and internal/retrieval; this file only proves the CLI
// wiring itself works end to end.
package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mom/internal/config"
)

// setupCLIEnv creates a fresh git repository (with one commit and no
// "origin" remote, so project detection exercises the local-fallback path)
// and a fresh HOME/XDG_DATA_HOME/XDG_CACHE_HOME, then chdirs into the
// repository for the duration of the test. Every mom command under test
// therefore works against an isolated, disposable database.
func setupCLIEnv(t *testing.T) {
	t.Helper()

	repoDir := t.TempDir()
	runGit(t, repoDir, "init")
	runGit(t, repoDir, "-c", "user.email=mom-test@example.com", "-c", "user.name=mom-test",
		"commit", "--allow-empty", "-m", "init")

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))

	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	if err := os.Chdir(repoDir); err != nil {
		t.Fatalf("os.Chdir(%q): %v", repoDir, err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(origDir); err != nil {
			t.Fatalf("restore cwd to %q: %v", origDir, err)
		}
	})
}

// setupNonGitCLIEnv prepares an isolated Mom database while running commands
// from an ordinary directory with no Git metadata.
func setupNonGitCLIEnv(t *testing.T) {
	t.Helper()

	workDir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))

	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("os.Chdir(%q): %v", workDir, err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(origDir); err != nil {
			t.Fatalf("restore cwd to %q: %v", origDir, err)
		}
	})
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// runMom executes the real "mom" command tree with args, capturing stdout
// and stderr separately (as cmd.OutOrStdout()/cmd.ErrOrStderr() would
// resolve them). Every invocation builds a brand-new command tree, matching
// how the real binary is invoked once per process.
func runMom(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()

	root := newRootCmd()
	var outBuf, errBuf bytes.Buffer
	root.SetOut(&outBuf)
	root.SetErr(&errBuf)
	root.SetArgs(args)

	err = root.Execute()
	return outBuf.String(), errBuf.String(), err
}

// TestContextAndSearch_EmptyDB_ReturnCleanly proves both commands work
// against a freshly migrated, empty database (no daemon, no prior
// "remember" calls): no error, and stdout/stderr shaped per each command's
// documented zero-result behavior (context.go, search.go).
func TestContextAndSearch_EmptyDB_ReturnCleanly(t *testing.T) {
	setupCLIEnv(t)

	stdout, stderr, err := runMom(t, "context", "fix", "the", "selenium", "grid")
	if err != nil {
		t.Fatalf("mom context: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if stdout != "" {
		t.Errorf("mom context on empty DB: stdout = %q, want empty", stdout)
	}
	if stderr == "" {
		t.Errorf("mom context on empty DB: stderr = %q, want a no-results note", stderr)
	}

	stdout, stderr, err = runMom(t, "search", "fix", "the", "selenium", "grid")
	if err != nil {
		t.Fatalf("mom search: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if stdout != "" {
		t.Errorf("mom search on empty DB: stdout = %q, want empty", stdout)
	}
	if stderr == "" {
		t.Errorf("mom search on empty DB: stderr = %q, want a no-matches note", stderr)
	}
}

func TestRememberAndSearch_WorkOutsideGitRepository(t *testing.T) {
	setupNonGitCLIEnv(t)

	stdout, stderr, err := runMom(t, "remember",
		"--id", "D-non-git",
		"--type", "decision",
		"--title", "Keep temporary workspace isolated",
		"--summary", "Non-Git directories receive their own Mom scope",
		"--status", "active",
	)
	if err != nil {
		t.Fatalf("mom remember outside Git: %v (stderr=%q)", err, stderr)
	}
	if got := strings.TrimSpace(stdout); got != "D-non-git" {
		t.Errorf("mom remember stdout = %q, want %q", got, "D-non-git")
	}

	stdout, stderr, err = runMom(t, "search", "temporary", "workspace", "--status", "all")
	if err != nil {
		t.Fatalf("mom search outside Git: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "D-non-git") {
		t.Errorf("mom search outside Git missing remembered memory:\n%s", stdout)
	}
}

// TestRememberGetHistorySupersede_RoundTrip drives the full lifecycle a
// human would from the CLI: remember a new memory, fetch it back, mark it
// active, supersede it with a replacement, and confirm the history chain
// and final head reflect that.
func TestRememberGetHistorySupersede_RoundTrip(t *testing.T) {
	setupCLIEnv(t)

	stdout, stderr, err := runMom(t, "remember",
		"--id", "D001",
		"--type", "decision",
		"--title", "Always create local Selenium driver",
		"--summary", "Local-only driver strategy",
		"--status", "active",
	)
	if err != nil {
		t.Fatalf("mom remember: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if got := strings.TrimSpace(stdout); got != "D001" {
		t.Errorf("mom remember: stdout = %q, want %q", got, "D001")
	}

	stdout, stderr, err = runMom(t, "get", "D001")
	if err != nil {
		t.Fatalf("mom get: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "id:         D001") {
		t.Errorf("mom get D001: stdout missing id line, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "status:     active") {
		t.Errorf("mom get D001: stdout missing status line, got:\n%s", stdout)
	}

	stdout, stderr, err = runMom(t, "supersede", "D001",
		"--id", "D018",
		"--type", "decision",
		"--title", "Allow RemoteWebDriver",
		"--summary", "Broader driver strategy",
	)
	if err != nil {
		t.Fatalf("mom supersede: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if got := strings.TrimSpace(stdout); got != "D018" {
		t.Errorf("mom supersede: stdout = %q, want %q", got, "D018")
	}

	stdout, stderr, err = runMom(t, "history", "D018")
	if err != nil {
		t.Fatalf("mom history: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "D001") || !strings.Contains(stdout, "D018") {
		t.Errorf("mom history D018: want both D001 and D018 in the chain, got:\n%s", stdout)
	}
	// Oldest-to-newest: D001's line must appear before D018's.
	if strings.Index(stdout, "D001") > strings.Index(stdout, "D018") {
		t.Errorf("mom history D018: expected D001 before D018 (oldest-to-newest), got:\n%s", stdout)
	}

	stdout, stderr, err = runMom(t, "get", "D001")
	if err != nil {
		t.Fatalf("mom get D001 (after supersede): unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "status:     superseded") {
		t.Errorf("mom get D001 after supersede: want status superseded, got:\n%s", stdout)
	}
}

// TestGet_UnknownID_ReturnsNonZeroExit proves a real error (unknown id)
// produces a non-zero exit via a returned error, not a silently successful
// no-op — the acceptance criterion "exit codes non-zero only on real
// errors" implies the converse too: a real error must not exit 0.
func TestGet_UnknownID_ReturnsNonZeroExit(t *testing.T) {
	setupCLIEnv(t)

	_, _, err := runMom(t, "get", "does-not-exist")
	if err == nil {
		t.Fatal("mom get does-not-exist: want error, got nil")
	}
}

// TestSearch_StatusFilter proves mom-5w5.6's "mom search --status" flag:
// the default ("latest") only reaches verified/active memories, exactly
// like automatic context, while "candidate"/"superseded"/"all" reach past
// that hard exclusion to memories automatic retrieval would never surface.
func TestSearch_StatusFilter(t *testing.T) {
	setupCLIEnv(t)

	// Three memories, one per lifecycle status under test, all boosted to
	// "verified"/"critical" confidence/importance so lexical_relevance ×
	// scope(project) × confidence × status × importance × recency clears
	// the real default MinimumScore (0.55) for the one status ("active",
	// eligible for automatic retrieval) that must survive the default
	// filter — exercising the actual production config (config.LoadDefault)
	// rather than a loosened test config, since search.go has no config
	// injection seam.
	remember := func(id, status string) {
		t.Helper()
		if _, stderr, err := runMom(t, "remember",
			"--id", id,
			"--type", "decision",
			"--title", "camshaft timing "+id,
			"--summary", "camshaft timing "+id+" summary",
			"--status", status,
			"--confidence", "verified",
			"--importance", "critical",
		); err != nil {
			t.Fatalf("mom remember %s: unexpected error: %v (stderr=%q)", id, err, stderr)
		}
	}
	remember("D020", "active")
	remember("D021", "candidate")
	remember("D022", "superseded")

	search := func(args ...string) string {
		t.Helper()
		stdout, stderr, err := runMom(t, append([]string{"search", "camshaft", "timing"}, args...)...)
		if err != nil {
			t.Fatalf("mom search %v: unexpected error: %v (stderr=%q)", args, err, stderr)
		}
		return stdout
	}

	if got := search(); strings.Contains(got, "D021") || strings.Contains(got, "D022") {
		t.Errorf("mom search (default/latest): want no candidate/superseded rows, got:\n%s", got)
	}
	if got := search(); !strings.Contains(got, "D020") {
		t.Errorf("mom search (default/latest): want D020 (active), got:\n%s", got)
	}

	if got := search("--status", "candidate"); !strings.Contains(got, "D021") || strings.Contains(got, "D020") || strings.Contains(got, "D022") {
		t.Errorf("mom search --status candidate: want only D021, got:\n%s", got)
	}

	if got := search("--status", "superseded"); !strings.Contains(got, "D022") || strings.Contains(got, "D020") || strings.Contains(got, "D021") {
		t.Errorf("mom search --status superseded: want only D022, got:\n%s", got)
	}

	if got := search("--status", "all"); !strings.Contains(got, "D020") || !strings.Contains(got, "D021") || !strings.Contains(got, "D022") {
		t.Errorf("mom search --status all: want D020, D021, and D022 all present, got:\n%s", got)
	}

	if _, _, err := runMom(t, "search", "camshaft", "--status", "not-a-real-filter"); err == nil {
		t.Fatal("mom search --status not-a-real-filter: want an error, got nil")
	}
}

// TestUpgrade_CreatesThenIsIdempotent proves "mom upgrade" (mom-5we.12
// scenario 3) brings a not-yet-existing database up to the current schema
// (proving it doesn't just no-op against a database that already exists from
// some other command), and that running it again against an
// already-current database succeeds cleanly with no error and no duplicate
// migration side effects — the same idempotence a daemon restart's automatic
// migration relies on.
func TestUpgrade_CreatesThenIsIdempotent(t *testing.T) {
	setupCLIEnv(t)

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("resolve db path: %v", err)
	}
	dbPath := paths.DBPath
	if _, err := os.Stat(dbPath); err == nil {
		t.Fatalf("database already exists at %q before first upgrade", dbPath)
	}

	// newUpgradeCmd prints via fmt.Println directly rather than
	// cmd.OutOrStdout(), so its confirmation text isn't visible on the
	// captured buffer here — a pre-existing, out-of-scope inconsistency.
	// A clean (nil) error plus the on-disk effects below are what this test
	// can verify.
	if _, _, err := runMom(t, "upgrade"); err != nil {
		t.Fatalf("mom upgrade (fresh): unexpected error: %v", err)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("database not created by upgrade: %v", err)
	}

	if _, _, err := runMom(t, "upgrade"); err != nil {
		t.Fatalf("mom upgrade (already current): unexpected error: %v", err)
	}
}
