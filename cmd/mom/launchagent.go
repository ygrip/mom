package main

// launchagent.go restarts the daemon through launchd on macOS when the user
// runs it as a launch agent. Spawning a second daemon beside a KeepAlive agent
// leaves launchd starting one that fails, every few seconds, forever.

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const launchAgentLabel = "dev.mom.daemon"

// launchAgentStartupBudget covers launchd's 10s respawn delay: macOS can kill
// the first launch of a just-replaced binary on a code signature mismatch, and
// only the retry starts.
const launchAgentStartupBudget = 20 * time.Second

// launchctlRunner runs launchctl with args and returns what it printed.
type launchctlRunner func(args ...string) ([]byte, error)

func runLaunchctl(args ...string) ([]byte, error) {
	return exec.Command("launchctl", args...).CombinedOutput()
}

// restartLaunchAgent restarts the launch agent and reports whether it did. An
// agent that runs some other binary is left alone, since restarting it would
// not start the binary being installed.
func restartLaunchAgent(momBin string, launchctl launchctlRunner) bool {
	target := fmt.Sprintf("gui/%d/%s", os.Getuid(), launchAgentLabel)

	description, err := launchctl("print", target)
	if err != nil {
		return false
	}
	if !strings.Contains(string(description), "program = "+momBin+"\n") {
		return false
	}

	_, err = launchctl("kickstart", "-k", target)
	return err == nil
}
