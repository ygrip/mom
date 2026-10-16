package codex

import (
	"context"
	"database/sql"
	"encoding/json"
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
// internal/hooks/claude's own helper of the same name/shape.
func shortXDGCacheDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mom-hook-cache-")
	if err != nil {
		t.Fatalf("create XDG_CACHE_HOME temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// setHookXDGEnv points config.NewPaths (and therefore this package's
// RunX functions, which call it directly) at fresh, test-local XDG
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
// same socket this package's RunX functions will independently resolve
// via their own config.NewPaths() call under the env vars setHookXDGEnv
// set), against a fresh migrated db. The daemon is stopped and its
// goroutine's exit awaited via t.Cleanup.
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
// origin remote) to use as a hook payload's "cwd". See
// internal/hooks/claude's own hookCWD helper for why this exact shape
// (one commit, no remote) is required to exercise
// internal/project.DetectProjectKeyWithFallback's local-fallback path.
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

// decodeHookOutput parses raw as the hookSpecificOutput JSON envelope,
// failing the test if it is not valid JSON in that shape — the contract
// SessionStart and UserPromptSubmit must meet on every path (see
// writeAdditionalContext), never empty and never plain text.
func decodeHookOutput(t *testing.T, raw []byte) hookOutput {
	t.Helper()
	var out hookOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\nstdout: %q", err, raw)
	}
	return out
}

// assertEmptyContextEnvelope asserts stdout is the JSON envelope for
// event with an empty additionalContext — the "nothing to say" shape
// SessionStart and UserPromptSubmit must still write instead of leaving
// stdout empty.
func assertEmptyContextEnvelope(t *testing.T, stdout []byte, event string) {
	t.Helper()
	out := decodeHookOutput(t, stdout)
	if out.HookSpecificOutput.HookEventName != event {
		t.Errorf("hookEventName = %q, want %q", out.HookSpecificOutput.HookEventName, event)
	}
	if out.HookSpecificOutput.AdditionalContext != "" {
		t.Errorf("additionalContext = %q, want empty", out.HookSpecificOutput.AdditionalContext)
	}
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
