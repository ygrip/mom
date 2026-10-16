// autostart_test.go covers EnsureRunning's decision logic — the parts that
// decide *whether* to spawn. The spawn itself is deliberately not
// exercised here: os.Executable() inside a test binary is the test binary,
// so a real spawn would run `<test-binary> daemon`, which is neither mom
// nor meaningful. Serve-backed tests elsewhere in this package already
// cover a genuinely listening daemon.
package daemon

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mom/internal/config"
)

// autostartPaths returns a Paths whose CacheDir is a fresh temp dir and
// whose SocketPath points inside it. shortSocketDir keeps the path under
// the sockaddr_un length limit.
func autostartPaths(t *testing.T) config.Paths {
	t.Helper()
	dir := shortSocketDir(t)
	return config.Paths{
		CacheDir:   dir,
		SocketPath: filepath.Join(dir, "mom.sock"),
		PIDPath:    filepath.Join(dir, "mom.pid"),
	}
}

func autostartConfig(enabled bool) *config.Config {
	cfg := config.DefaultConfig()
	cfg.Daemon.Autostart = enabled
	return &cfg
}

// TestSocketAlive_ListeningAndNot checks the probe both ways: a real
// listener is detected, and a path with nothing behind it is not.
func TestSocketAlive_ListeningAndNot(t *testing.T) {
	paths := autostartPaths(t)

	if SocketAlive(paths.SocketPath) {
		t.Fatal("SocketAlive reported a live daemon before anything was listening")
	}

	ln, err := net.Listen("unix", paths.SocketPath)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	if !SocketAlive(paths.SocketPath) {
		t.Error("SocketAlive did not detect a real listener")
	}
}

// TestEnsureRunning_AlreadyListening_NoAttempt verifies the fast path: a
// live daemon short-circuits before the rate limiter is even consulted, so
// the stamp file is never created. This matters because EnsureRunning runs
// on every session start — the common case must touch nothing.
func TestEnsureRunning_AlreadyListening_NoAttempt(t *testing.T) {
	paths := autostartPaths(t)

	ln, err := net.Listen("unix", paths.SocketPath)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	if !EnsureRunning(paths, autostartConfig(true)) {
		t.Fatal("EnsureRunning = false with a daemon already listening")
	}
	if _, err := os.Stat(filepath.Join(paths.CacheDir, stampName)); !os.IsNotExist(err) {
		t.Error("EnsureRunning recorded a spawn attempt despite a live daemon")
	}
}

// TestEnsureRunning_AutostartDisabled_NeverSpawns verifies that
// autostart = false is honored: no daemon, no attempt, no stamp file.
func TestEnsureRunning_AutostartDisabled_NeverSpawns(t *testing.T) {
	paths := autostartPaths(t)

	if EnsureRunning(paths, autostartConfig(false)) {
		t.Fatal("EnsureRunning = true with autostart disabled and no daemon")
	}
	if _, err := os.Stat(filepath.Join(paths.CacheDir, stampName)); !os.IsNotExist(err) {
		t.Error("EnsureRunning attempted a spawn with autostart disabled")
	}
}

// TestEnsureRunning_NilConfig_NeverSpawns covers the fail-open path a hook
// takes when config could not be loaded at all.
func TestEnsureRunning_NilConfig_NeverSpawns(t *testing.T) {
	paths := autostartPaths(t)

	if EnsureRunning(paths, nil) {
		t.Fatal("EnsureRunning = true with a nil config and no daemon")
	}
}

// TestClaimAttempt_RateLimitsWithinInterval is the crash-loop damper: the
// first attempt is granted and recorded, an immediate second is refused,
// and backdating the stamp past attemptInterval allows a retry. Without
// this, a daemon that dies on startup would be respawned by every hook in
// every session.
func TestClaimAttempt_RateLimitsWithinInterval(t *testing.T) {
	dir := shortSocketDir(t)

	if !claimAttempt(dir) {
		t.Fatal("first claimAttempt was refused")
	}
	if claimAttempt(dir) {
		t.Error("second claimAttempt within attemptInterval was granted")
	}

	stamp := filepath.Join(dir, stampName)
	old := time.Now().Add(-2 * attemptInterval)
	if err := os.Chtimes(stamp, old, old); err != nil {
		t.Fatalf("backdate stamp: %v", err)
	}
	if !claimAttempt(dir) {
		t.Error("claimAttempt refused after attemptInterval had elapsed")
	}
}

// TestClaimAttempt_EmptyCacheDir_Refuses guards the degenerate case where
// config.NewPaths failed to produce a cache directory: with nowhere to
// record attempts, the rate limiter cannot function, so no spawn is
// allowed rather than an unbounded one.
func TestClaimAttempt_EmptyCacheDir_Refuses(t *testing.T) {
	if claimAttempt("") {
		t.Error("claimAttempt granted an attempt with no cache directory")
	}
}

// TestAwaitSocket_TimesOut checks that the wait is bounded rather than
// hanging a hook when a spawned daemon never listens.
func TestAwaitSocket_TimesOut(t *testing.T) {
	paths := autostartPaths(t)

	start := time.Now()
	if awaitSocket(paths.SocketPath, 300*time.Millisecond) {
		t.Fatal("awaitSocket = true with nothing listening")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("awaitSocket took %s to give up on a 300ms budget", elapsed)
	}
}
