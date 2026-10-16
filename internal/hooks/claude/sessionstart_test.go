package claude

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"mom/internal/memory"
	"mom/internal/project"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mom/internal/config"
	"mom/internal/daemon"
	"mom/internal/db"
)

// shortXDGCacheDir returns a freshly created temp directory suitable to
// back XDG_CACHE_HOME in a test. It deliberately avoids t.TempDir(),
// whose path embeds the full (sometimes long) test name — AF_UNIX socket
// paths are capped at sizeof(sockaddr_un.sun_path) (104 bytes on
// macOS/BSD, 108 on Linux), which config.NewPaths's
// "<cache>/mom/mom.sock" plus a long test name can exceed. Mirrors
// internal/daemon/server_test.go's shortSocketDir.
func shortXDGCacheDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mom-hook-cache-")
	if err != nil {
		t.Fatalf("create XDG_CACHE_HOME temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// setHookXDGEnv points config.NewPaths (and therefore RunSessionStart/
// RunUserPromptSubmit, which call it directly) at fresh, test-local XDG
// directories, so these tests never touch the real user's
// ~/.local/share/mom or ~/.cache/mom. Returns the resolved Paths.
func setHookXDGEnv(t *testing.T) config.Paths {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", shortXDGCacheDir(t))

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("config.NewPaths: %v", err)
	}
	return paths
}

// newMigratedDB opens and migrates a fresh sqlite database under
// t.TempDir(), mirroring internal/daemon/server_test.go's own helper.
func newMigratedDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", path, err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Migrate(sqlDB, path); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	return sqlDB
}

// waitForSocket polls until a Unix socket exists (and accepts a dial) at
// path, or fails the test after a short deadline.
func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("unix", path, 50*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("socket %s never became dialable", path)
}

// looseConfig returns a config whose context-assembly thresholds are
// loose enough that a lightly-repeated seeded memory reliably survives
// ranking and Render's token budget, mirroring internal/daemon/
// server_test.go's testConfig.
func looseConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Context.MinimumScore = 0
	cfg.Context.MaxMemories = 10
	cfg.Context.TargetTokens = 1000
	cfg.Context.MaxTokens = 2000
	return &cfg
}

// startTestDaemon starts a real daemon.Serve at paths.SocketPath (the
// same socket RunSessionStart/RunUserPromptSubmit will independently
// resolve via their own config.NewPaths() call under the env vars
// setHookXDGEnv set), against a fresh migrated db. The daemon is stopped
// and its goroutine's exit awaited via t.Cleanup.
func startTestDaemon(t *testing.T, paths config.Paths) *sql.DB {
	t.Helper()

	sqlDB := newMigratedDB(t)
	cfg := looseConfig()

	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() { serveErr <- daemon.Serve(ctx, paths.SocketPath, sqlDB, cfg) }()

	t.Cleanup(func() {
		cancel()
		select {
		case <-serveErr:
		case <-time.After(5 * time.Second):
			t.Fatal("daemon.Serve did not return within 5s of shutdown")
		}
	})

	waitForSocket(t, paths.SocketPath)
	return sqlDB
}

// hookCWD returns a real git repository (initialized, one commit, no
// origin remote) to use as a hook payload's "cwd".
// internal/project.DetectProjectKeyWithFallback only falls back to
// path-based local project detection when git reports ErrNoRemote (a real
// repository with no configured origin) — a directory that is not a git
// repository at all fails the initial `git rev-parse --show-toplevel`
// outright instead of falling back — and that fallback itself
// (ResolveLocalProject) fingerprints the repo from its first commit, so a
// repo with no commits yet also fails rather than falling back cleanly.
// A real repo with one commit and no remote is realistic (most local
// checkouts have both) and exercises the actual fallback path these hooks
// rely on.
func hookCWD(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	run("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hook test repo\n"), 0o600); err != nil {
		t.Fatalf("write README.md in %s: %v", dir, err)
	}
	run("add", "-A")
	run("-c", "user.email=hooktest@example.com", "-c", "user.name=hook test", "commit", "-q", "-m", "init")

	return dir
}

// recoveryFileCount counts "*.jsonl" recovery files currently written
// under dir.
func recoveryFileCount(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read recovery dir %s: %v", dir, err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			n++
		}
	}
	return n
}

// TestRunSessionStart_WithDaemon_EmptyProjectPrintsNothing covers (a):
// against a real running daemon and a project mom holds nothing for, a
// well-formed SessionStart payload is processed without error and prints
// nothing at all.
//
// "Nothing to say" must look like silence rather than an empty "[MOM]"
// header — see TestRunSessionStart_WithDaemon_PrintsSessionOpenBlock for
// the case where there is something to say.
func TestRunSessionStart_WithDaemon_EmptyProjectPrintsNothing(t *testing.T) {
	paths := setHookXDGEnv(t)
	startTestDaemon(t, paths)

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_1","cwd":%q}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunSessionStart(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionStart returned error: %v", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("RunSessionStart wrote model-visible stdout: %q", stdout.String())
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunSessionStart wrote a recovery event despite a healthy daemon")
	}
}

// TestRunSessionStart_NoDaemon_FailsOpenWithRecoveryEvent covers (b): with
// no daemon listening and none startable, RunSessionStart still returns
// nil (never blocks or fails Claude Code's startup) and records a
// recovery event so the session start is not silently lost.
//
// This is also the one hook path that is deliberately NOT silent. "No
// significant model-visible output" holds everywhere else, but a
// memory system that has died says nothing and a memory system with
// nothing to say also says nothing, and those two states are worth
// distinguishing — see RunSessionStart's package doc.
func TestRunSessionStart_NoDaemon_FailsOpenWithRecoveryEvent(t *testing.T) {
	paths := setHookXDGEnv(t) // no startTestDaemon call: socket never exists.

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_2","cwd":%q}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunSessionStart(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionStart returned error with no daemon running: %v", err)
	}
	if got := strings.TrimSpace(stdout.String()); got != daemonUnavailableNotice {
		t.Errorf("stdout = %q, want the daemon-unavailable notice %q", got, daemonUnavailableNotice)
	}
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 1 {
		t.Errorf("recovery file count = %d, want exactly 1 after a daemon-unreachable SessionStart", got)
	}
}

// TestRunSessionStart_MalformedStdin_DoesNotPanic covers (e) for
// SessionStart: garbage/empty stdin must never panic or return an error,
// with or without a daemon present.
func TestRunSessionStart_MalformedStdin_DoesNotPanic(t *testing.T) {
	setHookXDGEnv(t)

	cases := []string{
		``,
		`not json at all`,
		`{"session_id": 123}`, // wrong type for session_id
		`null`,
	}
	for _, in := range cases {
		var stdout, stderr bytes.Buffer
		err := RunSessionStart(strings.NewReader(in), &stdout, &stderr)
		if err != nil {
			t.Errorf("RunSessionStart(%q) returned error: %v", in, err)
		}
	}
}

// TestRunSessionStart_WithDaemon_PrintsSessionOpenBlock proves the hook
// surfaces the daemon's session-open block when the project actually has
// memory on file. This is the behavior that makes recall automatic at
// session start, where there is no prompt for ranking to work from, so it
// needs a test that fails if the block silently stops being emitted.
func TestRunSessionStart_WithDaemon_PrintsSessionOpenBlock(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)

	cwd := hookCWD(t)
	projectKey, err := project.DetectProjectKeyWithFallback(
		context.Background(), project.NewLocalProjectStore(sqlDB), cwd)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback(%q): %v", cwd, err)
	}

	m := &memory.Memory{
		ID:        "D-sessionopen",
		Type:      memory.TypeDecision,
		Status:    memory.StatusVerified,
		ProjectID: sql.NullString{String: projectKey, Valid: true},
		Title:     "Sockets are the only daemon transport",
		Summary:   "The daemon speaks Unix sockets only; there is no HTTP surface.",
	}
	if err := memory.NewStore(sqlDB).Create(context.Background(), m); err != nil {
		t.Fatalf("Create seed memory: %v", err)
	}

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_block","cwd":%q}`, cwd))
	var stdout, stderr bytes.Buffer
	if err := RunSessionStart(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionStart returned error: %v", err)
	}

	got := stdout.String()
	if !strings.HasPrefix(got, "[MOM]") {
		t.Fatalf("session-open output = %q, want it to start with the [MOM] header", got)
	}
	if !strings.Contains(got, projectKey) {
		t.Errorf("session-open output does not name the project %q: %q", projectKey, got)
	}
	if !strings.Contains(got, "D-sessionopen") {
		t.Errorf("session-open output does not list the project's memory: %q", got)
	}
}
