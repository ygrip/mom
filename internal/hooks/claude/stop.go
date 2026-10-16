// stop.go implements the Claude Code Stop hook
// (MOM_IMPLEMENTATION_PLAN_v2.md §16.4): record the turn's outcome — files
// touched and known test state — via the daemon's "event" action, using
// the existing AdaptTurnEnd adapter. Per this task's explicit scoping,
// candidate extraction (deciding which of the turn's activity is worth
// promoting to a durable memory) is NOT implemented here — that is
// mom-u2z.1's job; this hook only records the raw turn outcome via the
// event mechanism, the same "cheap structured recording" contract §16.3
// establishes for PostToolUse. §17's fail-open policy governs every
// failure path: an unreachable/rejecting daemon falls back to §18's
// recovery journal, and this hook always returns nil.
//
// # Stdin/stdout contract (CONFIRMED GAP — mom-1ck.8)
//
// Verified against https://code.claude.com/docs/en/hooks and independently
// cross-checked real captured payloads: Claude Code's real Stop hook
// payload is {session_id, transcript_path, cwd, hook_event_name,
// stop_hook_active} — it carries NO files_touched or test_state field at
// all. This file's original files_touched/test_state fields were an
// unverified guess, now confirmed wrong: they will never be populated
// from a real Claude Code Stop hook. Parsing is left permissive
// (unknown/missing fields decode to zero value, same as this package's
// other hooks) since that shape is harmless — files_touched stays nil
// and test_state defaults to "unknown" below — but callers should not
// expect this hook to ever actually receive that data from Claude Code
// itself; today's per-turn file/test-state signal instead comes from
// PostToolUse's own Edit/Test event journaling (posttooluse.go), not
// from Stop. stop_hook_active (true when Claude is already in a
// forced-continuation loop from a prior Stop block) is not read here
// since this hook never blocks and so has no loop to guard against.
//
// # Unresolved failures (mom-1ck.9)
//
// §16.4 also lists "record unresolved failures" among this hook's
// responsibilities. events.NewTurnEndEvent now carries an
// unresolved_failures field, but — exactly like files_touched/test_state
// above — the real Stop stdin payload carries no such data for this hook
// to read. Unlike those two fields, there is also no other hook-local
// source to substitute: PostToolUse's tool_failure events already land in
// the event journal, but this hook process is a stateless one-shot CLI
// invocation with no read path back to that journal (hooks only ever
// write to the daemon via sendEvent, never query it). Rather than add a
// new daemon query action to give a Stop-hook process read access purely
// for this, unresolved_failures is derived server-side: dispatchEvent
// (internal/daemon/dispatch.go) already holds a DB handle when it
// journals an EventTurnEnd, so it looks up this session's tool_failure
// events since the prior turn_end and fills the field in there. This hook
// always passes nil for unresolvedFailures; the daemon overwrites it.
package claude

import (
	"encoding/json"
	"io"
	"strings"
	"time"

	"mom/internal/config"
)

// stopInput is a permissive parse of Stop's stdin JSON — see this file's
// package doc comment for the field-set assumption.
type stopInput struct {
	SessionID    string   `json:"session_id"`
	CWD          string   `json:"cwd"`
	FilesTouched []string `json:"files_touched"`
	TestState    string   `json:"test_state"`
}

// RunStop implements the "mom hook claude stop" command body. It always
// returns nil: per §17, this hook must never block or fail the agent's
// turn from ending regardless of mom's own health.
func RunStop(stdin io.Reader, stdout, stderr io.Writer) error {
	var in stopInput
	// A malformed or empty stdin payload decodes to the zero value here
	// (the decode error is deliberately ignored, not propagated); an
	// empty FilesTouched/TestState is handled by the defaulting below
	// rather than producing a malformed event.
	_ = json.NewDecoder(stdin).Decode(&in)

	testState := strings.TrimSpace(in.TestState)
	if testState == "" {
		testState = "unknown"
	}

	paths, err := config.NewPaths()
	if err != nil {
		return nil
	}

	ev := AdaptTurnEnd(in.SessionID, "", in.FilesTouched, testState, nil, time.Now())
	if !sendEvent(paths, ev, "claude", in.CWD, in.SessionID) {
		writeRecoveryEvent(paths.RecoveryDir, string(ev.Type), in.SessionID, in.CWD, ev.Payload)
	}
	return nil
}
