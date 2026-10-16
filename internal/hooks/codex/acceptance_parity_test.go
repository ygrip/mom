// acceptance_parity_test.go extends mom-5we.5's invariant (4) proof — "Mom
// timeout does not block the agent" — beyond failure_policy_test.go's
// existing TestHungDaemon_RepresentativeHooksFailOpenWithinTimeout, which
// covers only UserPromptSubmit for each of Claude/Codex. §38.5 states the
// invariant generically ("does not block agent", not "does not block
// UserPromptSubmit"), and PostToolUse is separately called out by its own
// invariant (6) as needing to be cheap/non-blocking — so this file runs the
// same hung-listener scenario against PostToolUse for both harnesses,
// proving the fail-open timeout bound holds broadly rather than for one
// hook type only.
//
// This lives in the external codex_test package (like failure_policy_test.go
// and parity_test.go, which it is deliberately grouped alongside) so it can
// reuse their unexported helpers (setHookXDGEnv, sharedRepo,
// hungHookListener, recoveryFileCountAt) and drive both internal/hooks/claude
// and internal/hooks/codex side by side without an import cycle.
package codex_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"mom/internal/hooks/claude"
	"mom/internal/hooks/codex"
)

// TestHungDaemon_PostToolUse_FailsOpenWithinTimeout mirrors
// TestHungDaemon_RepresentativeHooksFailOpenWithinTimeout's hung-listener
// setup (a bare Unix listener that accepts but never responds), but drives
// PostToolUse instead of UserPromptSubmit for both Claude and Codex.
func TestHungDaemon_PostToolUse_FailsOpenWithinTimeout(t *testing.T) {
	paths := setHookXDGEnv(t)
	hungHookListener(t, paths.SocketPath)
	repo := sharedRepo(t)

	const timeoutBound = 4 * time.Second // hookTimeout (2s) plus generous CI slack

	t.Run("claude", func(t *testing.T) {
		stdin := fmt.Sprintf(`{"session_id":"hung-ptu-claude","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"a.go"}}`, repo)
		var out, errw bytes.Buffer

		start := time.Now()
		err := claude.RunPostToolUse(strings.NewReader(stdin), &out, &errw)
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("claude.RunPostToolUse returned error against a hung daemon: %v", err)
		}
		if elapsed > timeoutBound {
			t.Fatalf("claude.RunPostToolUse took %s against a hung daemon, want within %s", elapsed, timeoutBound)
		}
	})

	t.Run("codex", func(t *testing.T) {
		stdin := fmt.Sprintf(`{"session_id":"hung-ptu-codex","cwd":%q,"event_type":"edit","payload":{"files_touched":["a.go"]}}`, repo)
		var out, errw bytes.Buffer

		start := time.Now()
		err := codex.RunPostToolUse(strings.NewReader(stdin), &out, &errw)
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("codex.RunPostToolUse returned error against a hung daemon: %v", err)
		}
		if elapsed > timeoutBound {
			t.Fatalf("codex.RunPostToolUse took %s against a hung daemon, want within %s", elapsed, timeoutBound)
		}
	})

	if got, want := recoveryFileCountAt(t, paths.RecoveryDir), 2; got != want {
		t.Errorf("recovery file count after two hung-daemon PostToolUse calls = %d, want %d", got, want)
	}
}
