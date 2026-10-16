package daemon

import (
	"errors"
	"os/exec"
	"syscall"
)

// stillActive is the exit code GetExitCodeProcess reports for a process
// that has not exited yet (STILL_ACTIVE in the Win32 headers). A process
// handle stays openable after the process exits for as long as anyone
// holds a handle to it, so the handle alone is not proof of liveness.
const stillActive = 259

// errorInvalidParameter is what OpenProcess reports for a pid no process
// owns. The syscall package defines only a handful of Win32 error codes
// and not this one, so it is spelled out here.
const errorInvalidParameter = syscall.Errno(87)

// detachedProcess and createNoWindow are process creation flags absent
// from the syscall package: DETACHED_PROCESS gives the child no console
// at all, and CREATE_NO_WINDOW suppresses the console window Windows would otherwise
// the console window Windows would otherwise pop up for it.
const (
	detachedProcess = 0x00000008
	createNoWindow  = 0x08000000
)

// ProcessAlive reports whether pid names a currently running process.
// Windows has no signal-0 equivalent, so this opens the process and asks
// for its exit code instead.
func ProcessAlive(pid int) bool {
	h, err := syscall.OpenProcess(syscall.PROCESS_QUERY_INFORMATION, false, uint32(pid))
	if err != nil {
		// ERROR_INVALID_PARAMETER is what OpenProcess reports for a pid
		// that does not exist. Anything else — most plausibly access
		// denied on a process owned by another user — means the process
		// is there but not inspectable, so assume alive rather than
		// risk clobbering a live daemon's socket/pidfile.
		return !errors.Is(err, errorInvalidParameter)
	}
	defer syscall.CloseHandle(h)

	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == stillActive
}

// TerminateProcess asks pid to shut down. Windows has no SIGTERM, and a
// console control event cannot be delivered to a detached, console-less
// daemon, so the only option is an abrupt termination: the daemon's
// shutdown handler does not run. That is survivable because every write
// goes through a SQLite transaction, which is crash-safe by design.
func TerminateProcess(pid int) error {
	h, err := syscall.OpenProcess(syscall.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	return syscall.TerminateProcess(h, 1)
}

// DetachChild configures cmd so the spawned daemon outlives the
// short-lived process that started it. DETACHED_PROCESS breaks the
// inherited console (the Unix session equivalent), a new process group
// keeps Ctrl-C in the starter's console from reaching the daemon, and
// CREATE_NO_WINDOW stops a console window from flashing up.
func DetachChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | detachedProcess | createNoWindow,
	}
}

// KillProcess stops pid without giving it a chance to clean up. Windows
// has only the one abrupt mechanism, so this is identical to
// TerminateProcess; it exists so callers that escalate stay portable.
func KillProcess(pid int) error {
	return TerminateProcess(pid)
}
