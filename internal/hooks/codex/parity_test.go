// parity_test.go is the strongest proof for mom-1ck.5's acceptance
// criteria — "Codex sessions produce the same internal events and the
// same project identity as Claude" — by running a Claude hook function
// and its Codex equivalent against the very same real daemon/db with
// equivalent input and checking they produce equivalent server-side
// effects, differing only in the recorded Agent.
//
// This lives in an external "codex_test" package (rather than inside
// package codex) specifically so it can import both internal/hooks/claude
// and internal/hooks/codex side by side without any import cycle — neither
// production package imports the other.
package codex_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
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
	"mom/internal/hooks/claude"
	"mom/internal/hooks/codex"
	"mom/internal/memory"
	"mom/internal/project"
)

// The helpers below are intentionally self-contained duplicates of the
// ones internal/hooks/claude and internal/hooks/codex each keep in their
// own (internal, package-scoped) test files: this file lives in an
// external _test package specifically to import both production packages
// side by side, so it cannot reach either package's unexported test
// helpers.

func shortXDGCacheDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mom-hook-parity-cache-")
	if err != nil {
		t.Fatalf("create XDG_CACHE_HOME temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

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

func looseConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Context.MinimumScore = 0
	cfg.Context.MaxMemories = 10
	cfg.Context.TargetTokens = 1000
	cfg.Context.MaxTokens = 2000
	return &cfg
}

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

// sharedRepo returns one real git repository (initialized, one commit, no
// origin remote) that both the Claude and Codex calls in a parity test
// use as "cwd" — they must resolve to the *same* project identity for the
// parity claim to mean anything.
func sharedRepo(t *testing.T) string {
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
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("parity test repo\n"), 0o600); err != nil {
		t.Fatalf("write README.md in %s: %v", dir, err)
	}
	run("add", "-A")
	run("-c", "user.email=hooktest@example.com", "-c", "user.name=hook test", "commit", "-q", "-m", "init")

	return dir
}

// TestSessionStartParity_ClaudeAndCodex_RegisterEquivalentSessions runs
// claude.RunSessionStart and codex.RunSessionStart against the same real
// daemon/db, with the same cwd (same project identity) and distinct
// session ids, and checks the two resulting session rows are equivalent —
// same project, same branch — differing only in the recorded Agent.
func TestSessionStartParity_ClaudeAndCodex_RegisterEquivalentSessions(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)
	repo := sharedRepo(t)

	claudeStdin := strings.NewReader(fmt.Sprintf(`{"session_id":"parity-claude","cwd":%q}`, repo))
	var claudeOut, claudeErr bytes.Buffer
	if err := claude.RunSessionStart(claudeStdin, &claudeOut, &claudeErr); err != nil {
		t.Fatalf("claude.RunSessionStart returned error: %v", err)
	}

	codexStdin := strings.NewReader(fmt.Sprintf(`{"session_id":"parity-codex","cwd":%q}`, repo))
	var codexOut, codexErr bytes.Buffer
	if err := codex.RunSessionStart(codexStdin, &codexOut, &codexErr); err != nil {
		t.Fatalf("codex.RunSessionStart returned error: %v", err)
	}

	sessions := project.NewSessionStore(sqlDB)
	claudeSess, err := sessions.GetSession(context.Background(), "parity-claude")
	if err != nil {
		t.Fatalf("GetSession(parity-claude): %v", err)
	}
	codexSess, err := sessions.GetSession(context.Background(), "parity-codex")
	if err != nil {
		t.Fatalf("GetSession(parity-codex): %v", err)
	}

	if claudeSess.Agent != "claude" {
		t.Errorf("claude session Agent = %q, want %q", claudeSess.Agent, "claude")
	}
	if codexSess.Agent != "codex" {
		t.Errorf("codex session Agent = %q, want %q", codexSess.Agent, "codex")
	}
	if claudeSess.ProjectID != codexSess.ProjectID {
		t.Errorf("project identity differs between harnesses: claude=%q codex=%q", claudeSess.ProjectID, codexSess.ProjectID)
	}
	if claudeSess.Branch != codexSess.Branch {
		t.Errorf("branch differs between harnesses: claude=%v codex=%v", claudeSess.Branch, codexSess.Branch)
	}
}

// TestUserPromptSubmitParity_ClaudeAndCodex_RetrieveEquivalentContext
// runs claude.RunUserPromptSubmit and codex.RunUserPromptSubmit against
// the same real daemon/db and the same seeded memory/prompt/cwd, and
// checks both surface the same memory id in their rendered context —
// proving retrieval and project identity are identical regardless of
// which harness's hook is invoked, exactly as mom-1ck.5 requires ("no
// Codex-specific memory format or store").
func TestUserPromptSubmitParity_ClaudeAndCodex_RetrieveEquivalentContext(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)
	repo := sharedRepo(t)

	store := memory.NewStore(sqlDB)
	m := &memory.Memory{
		ID:      "D900",
		Type:    memory.TypeDecision,
		Status:  memory.StatusVerified,
		Title:   "narwhal narwhal",
		Summary: "narwhal narwhal summary",
	}
	if err := store.Create(context.Background(), m); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	claudeStdin := strings.NewReader(fmt.Sprintf(`{"session_id":"parity-claude","cwd":%q,"prompt":"narwhal"}`, repo))
	var claudeOut, claudeErr bytes.Buffer
	if err := claude.RunUserPromptSubmit(claudeStdin, &claudeOut, &claudeErr); err != nil {
		t.Fatalf("claude.RunUserPromptSubmit returned error: %v", err)
	}

	codexStdin := strings.NewReader(fmt.Sprintf(`{"session_id":"parity-codex","cwd":%q,"prompt":"narwhal"}`, repo))
	var codexOut, codexErr bytes.Buffer
	if err := codex.RunUserPromptSubmit(codexStdin, &codexOut, &codexErr); err != nil {
		t.Fatalf("codex.RunUserPromptSubmit returned error: %v", err)
	}

	if claudeOut.Len() == 0 || codexOut.Len() == 0 {
		t.Fatalf("expected non-empty context from both harnesses; claude=%q codex=%q", claudeOut.String(), codexOut.String())
	}
	if !strings.Contains(claudeOut.String(), "D900") {
		t.Errorf("claude context does not mention seeded memory D900: %q", claudeOut.String())
	}
	if !strings.Contains(codexOut.String(), "D900") {
		t.Errorf("codex context does not mention seeded memory D900: %q", codexOut.String())
	}
}
