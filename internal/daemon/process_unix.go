//go:build !windows

package daemon

import (
	"errors"
	"os/exec"
	"syscall"
)

// ProcessAlive reports whether pid names a currently running process.
// Signal 0 sends nothing; it performs only the existence and permission
// check, which is the cheapest liveness probe available.
func ProcessAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	if errors.Is(err, syscall.ESRCH) {
		return false
	}
	// EPERM (process exists, owned by another user) or any other
	// unexpected errno: assume alive rather than risk clobbering a live
	// daemon's socket/pidfile.
	return true
}

// TerminateProcess asks pid to shut down. SIGTERM is catchable, so the
// daemon's signal handler runs and it closes down cleanly.
func TerminateProcess(pid int) error {
	return syscall.Kill(pid, syscall.SIGTERM)
}

// DetachChild configures cmd so the spawned daemon outlives the
// short-lived process that started it. Setsid puts the child in its own
// session and process group, so a signal sent to the starter's group —
// or the starter simply exiting — does not take the daemon with it.
func DetachChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// KillProcess stops pid without giving it a chance to clean up. It is the
// escalation for a process that ignored TerminateProcess, not a first
// resort.
func KillProcess(pid int) error {
	return syscall.Kill(pid, syscall.SIGKILL)
}
