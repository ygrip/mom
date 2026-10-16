// precompact.go implements the Claude Code PreCompact hook
// (MOM_IMPLEMENTATION_PLAN_v2.md §16.6): record that the harness is about
// to compact/summarize its conversation, via the daemon's "event" action
// and the existing AdaptCompact adapter — "avoid relying on conversation
// compaction for persistent memory" (§16.6) starts with the fact of
// compaction itself being durably recorded.
//
// It also re-injects mom's [MOM] block on the way in. The worry mom is
// built around is "avoid relying on conversation compaction for persistent
// memory", and compaction is the one moment where that risk is concrete:
// whatever the agent knew about this project is about to be summarized,
// lossily, by a model. Printing the block here puts the durable version —
// project key, active workstream handoff, recent memories — into the
// context on the far side of the summary, where it is stated fact rather
// than something that survived a paraphrase.
//
// The workstream half of that block is only non-empty because
// mom_workstream_set now exists to write one; before it, preserving
// active workstream state had no state to preserve.
//
// The fail-open rule still governs: an unreachable or rejecting daemon
// falls back to the recovery journal, and this hook always returns nil so
// compaction itself is never blocked.
//
// # Stdin/stdout contract (ASSUMPTION — flagged for verification)
//
// As of authoring time this file assumes stdin is one JSON object:
//
//	{"session_id": "...", "cwd": "..."}
//
// parsed permissively the same way this package's other hooks are
// (unknown fields, e.g. a real payload's "trigger"/"custom_instructions",
// are ignored since AdaptCompact carries no such field today).
package claude

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"mom/internal/config"
)

// preCompactInput is a permissive parse of PreCompact's stdin JSON — see
// this file's package doc comment for the field-set assumption.
type preCompactInput struct {
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
}

// RunPreCompact implements the "mom hook claude pre-compact" command
// body. It always returns nil: per §17, this hook must never block or
// fail compaction regardless of mom's own health.
func RunPreCompact(stdin io.Reader, stdout, stderr io.Writer) error {
	var in preCompactInput
	// A malformed or empty stdin payload decodes to the zero value here
	// (the decode error is deliberately ignored, not propagated); an
	// empty Session/CWD is still handled safely below.
	_ = json.NewDecoder(stdin).Decode(&in)

	paths, err := config.NewPaths()
	if err != nil {
		return nil
	}

	ev := AdaptCompact(in.SessionID, "", time.Now())
	if !sendEvent(paths, ev, "claude", in.CWD, in.SessionID) {
		writeRecoveryEvent(paths.RecoveryDir, string(ev.Type), in.SessionID, in.CWD, ev.Payload)
		return nil
	}

	// Re-state the durable context on the far side of the summary. This
	// reuses the session-start block rather than inventing a second
	// format: what an agent needs after compaction is the same thing it
	// needed at session start — where it is, what is in flight, and what
	// this project already knows. A daemon that returns nothing (no
	// project, nothing recorded) prints nothing, as everywhere else.
	if block := sessionOpenBlock(paths, in.SessionID, in.CWD); block != "" {
		fmt.Fprintln(stdout, block)
	}
	return nil
}
