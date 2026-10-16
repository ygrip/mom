// autostart.go implements config.DaemonConfig.Autostart, which until now
// was a configuration field nothing read: mom shipped an `autostart =
// true` default and no code path that ever acted on it. The practical
// consequence was severe and silent — once the daemon stopped, every hook
// fell open into the on-disk recovery journal and every MCP tool returned "daemon
// unreachable", with no channel telling anyone. A week of hook traffic can
// accumulate in recovery/ that way without a single visible symptom.
//
// EnsureRunning closes that gap: a hook that finds no daemon starts one.
// Three properties matter more than speed here:
//
//   - It must never block a hook for long. The fail-open rule applies
//     unchanged — mom may fail, but a hook must not fail the agent — so a
//     daemon that will not start is a silent no-op to every caller except
//     SessionStart, which is the one hook with a channel back to the user.
//   - It must not amplify a crash loop. A daemon that dies on startup would
//     otherwise be respawned by every single PostToolUse hook. The stamp
//     file below bounds spawn attempts to one per attemptInterval per user,
//     independently of how many hooks fire in that window.
//   - It must not fight the daemon's own single-instance guard.
//     AcquirePIDFile (server.go) already makes a second daemon refuse to
//     start, so losing a spawn race costs one short-lived process, never a
//     split brain over the socket or database.
package daemon

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"mom/internal/config"
)

const (
	// probeTimeout bounds the "is a daemon already listening?" dial. A
	// live daemon on a local Unix socket accepts effectively instantly, so
	// this only needs to be long enough to survive scheduler noise.
	probeTimeout = 200 * time.Millisecond

	// startupBudget bounds how long EnsureRunning waits for a freshly
	// spawned daemon to begin accepting connections before giving up.
	// This is a hook running inline in session startup, and mom's own
	// acceptance tests hold every hook to under 3 seconds against a dead
	// daemon, so the budget has to leave headroom under that rather than
	// consume it. A daemon that needs longer than this
	// to listen still finishes starting — the hook simply stops waiting
	// and takes the fail-open path, and the next session finds it up.
	startupBudget = 1500 * time.Millisecond

	// pollInterval is how often the socket is re-probed while waiting out
	// startupBudget.
	pollInterval = 100 * time.Millisecond

	// attemptInterval is the minimum spacing between spawn attempts,
	// enforced via the stamp file. It is the crash-loop damper: a daemon
	// that dies immediately is retried at most once a minute no matter how
	// many hooks fire, so a broken install costs a trickle of short-lived
	// processes rather than one per tool call.
	attemptInterval = 60 * time.Second

	// stampName is the file under CacheDir whose modification time records
	// the last spawn attempt. Its contents are irrelevant — only the mtime
	// is read — so a zero-byte file is the whole mechanism.
	stampName = "autostart.stamp"
)

// SocketAlive reports whether a daemon is currently accepting connections
// on socketPath. It only establishes and closes a connection; it sends no
// request, so it is safe to call as often as a caller likes and cannot
// perturb daemon state.
func SocketAlive(socketPath string) bool {
	conn, err := net.DialTimeout("unix", socketPath, probeTimeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// EnsureRunning returns true when a daemon is accepting connections on
// paths.SocketPath, starting one in the background first if necessary.
//
// It returns false — never an error — when autostart is disabled, when the
// spawn was suppressed by the rate limiter, or when the daemon failed to
// come up within startupBudget. Callers treat false exactly as they
// already treat an unreachable daemon: fall back to the recovery journal
// and carry on. The only caller that surfaces false to a human is
// the SessionStart hook, which has model-visible stdout.
func EnsureRunning(paths config.Paths, cfg *config.Config) bool {
	if SocketAlive(paths.SocketPath) {
		return true
	}
	if cfg == nil || !cfg.Daemon.Autostart {
		return false
	}
	if !claimAttempt(paths.CacheDir) {
		// Another attempt happened within attemptInterval and evidently
		// did not produce a listening daemon, or we would have returned
		// above. Respawning now would only add to a crash loop.
		return false
	}
	if err := spawnDaemon(paths); err != nil {
		return false
	}
	return awaitSocket(paths.SocketPath, startupBudget)
}

// claimAttempt reports whether a spawn attempt may proceed now, recording
// the attempt when it may. It is a best-effort damper, not a lock: two
// hooks racing here can both be granted an attempt, which is harmless
// because AcquirePIDFile makes the loser's daemon exit immediately.
//
// A stamp file that cannot be read is treated as "no recent attempt" so a
// fresh install (or a wiped cache directory) is never blocked from
// starting a daemon; a stamp file that cannot be written is likewise
// non-fatal, since failing to record an attempt can only cost an extra
// retry later, never correctness.
func claimAttempt(cacheDir string) bool {
	if cacheDir == "" {
		return false
	}
	stamp := filepath.Join(cacheDir, stampName)

	if info, err := os.Stat(stamp); err == nil {
		if time.Since(info.ModTime()) < attemptInterval {
			return false
		}
	}

	now := time.Now()
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		return true
	}
	// WriteFile on an existing file truncates without necessarily
	// advancing mtime on every filesystem; set it explicitly so the
	// interval check above is reliable.
	_ = os.Chtimes(stamp, now, now)
	return true
}

// spawnDaemon starts `mom daemon` as a detached background process.
//
// The binary is resolved via os.Executable rather than a PATH lookup for
// "mom": a hook is itself running from that binary, so this guarantees the
// daemon is the same build as the hook that started it — no version skew,
// and no dependence on the hook process's PATH, which a coding agent may
// have narrowed.
//
// DetachChild detaches the daemon from the hook's process group so it
// survives the hook exiting and is not killed by a signal sent to the
// agent's group; how that is spelled differs per platform.
//
// Stdout and stderr are appended to CacheDir/daemon.log, matching where a
// manually started daemon already writes, so startup failures remain
// diagnosable after the fact; stdin is /dev/null-equivalent (nil).
func spawnDaemon(paths config.Paths) error {
	bin, err := os.Executable()
	if err != nil {
		return err
	}

	logPath := filepath.Join(paths.CacheDir, "daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()

	cmd := exec.Command(bin, "daemon")
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	DetachChild(cmd)

	if err := cmd.Start(); err != nil {
		return err
	}
	// Release the child: nothing here will ever call Wait, and a hook
	// process is too short-lived to reap it anyway. The daemon is
	// reparented to init once this process exits.
	return cmd.Process.Release()
}

// awaitSocket polls socketPath until a daemon accepts a connection or
// budget elapses, reporting whether it came up in time.
func awaitSocket(socketPath string, budget time.Duration) bool {
	deadline := time.Now().Add(budget)
	for {
		if SocketAlive(socketPath) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(pollInterval)
	}
}
