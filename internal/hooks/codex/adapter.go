// Package codex is the Codex hook adapter: it translates Codex's
// harness-specific lifecycle events into mom's agent-neutral
// internal/events.Event model, the same way internal/hooks/claude does for
// Claude Code (MOM_IMPLEMENTATION_PLAN_v2.md §16 Hook Integration
// Strategy, §23 Cross-Agent Continuity).
//
// Codex's real global hook/lifecycle input format is not defined anywhere
// in this codebase yet (that is mom-1ck.5's job — "map Codex's supported
// global lifecycle events onto the same internal event model", including
// documenting any Claude hooks with no Codex equivalent). This file is
// deliberately minimal: one adapter function per event type, each taking
// the same logical inputs internal/hooks/claude's equivalent takes and
// building the identical internal/events.Event via the same
// internal/events constructor. That is enough to prove the acceptance
// criterion for this task — "adding a harness requires no core change" —
// without needing Codex's actual hook protocol to exist first: when
// mom-1ck.5 wires up real Codex hook stdin, it plugs into these functions
// (or extends them) rather than duplicating event-shape logic.
package codex

import (
	"time"

	"mom/internal/events"
)

// AdaptSessionStart builds an EventSessionStart from a Codex session-start
// lifecycle event's session id, detected project id, agent name, and
// detected git branch (§16.1).
func AdaptSessionStart(sessionID, projectID, agent, branch string, ts time.Time) events.Event {
	return events.NewSessionStartEvent(sessionID, projectID, agent, branch, ts)
}

// AdaptPrompt builds an EventPrompt from a Codex user-prompt lifecycle
// event's prompt text (§16.2).
func AdaptPrompt(sessionID, projectID, promptText string, ts time.Time) events.Event {
	return events.NewPromptEvent(sessionID, projectID, promptText, ts)
}

// AdaptEdit builds an EventEdit from a Codex tool-use lifecycle event that
// reports a file edit (§16.3).
func AdaptEdit(sessionID, projectID string, filesTouched []string, ts time.Time) events.Event {
	return events.NewEditEvent(sessionID, projectID, filesTouched, ts)
}

// AdaptCommand builds an EventCommand from a Codex tool-use lifecycle
// event that reports a shell command (§16.3).
func AdaptCommand(sessionID, projectID, command string, exitCode int, ts time.Time) events.Event {
	return events.NewCommandEvent(sessionID, projectID, command, exitCode, ts)
}

// AdaptTest builds an EventTest from a Codex tool-use lifecycle event that
// reports a test run (§16.3).
func AdaptTest(sessionID, projectID, testCommand, status string, ts time.Time) events.Event {
	return events.NewTestEvent(sessionID, projectID, testCommand, status, ts)
}

// AdaptError builds an EventError from a Codex tool-use lifecycle event
// that reports an error (§16.3).
func AdaptError(sessionID, projectID, message string, ts time.Time) events.Event {
	return events.NewErrorEvent(sessionID, projectID, message, ts)
}

// AdaptToolFailure builds an EventToolFailure from a Codex tool-use
// lifecycle event that reports a failed tool invocation (§16.3).
func AdaptToolFailure(sessionID, projectID, tool, reason string, ts time.Time) events.Event {
	return events.NewToolFailureEvent(sessionID, projectID, tool, reason, ts)
}

// AdaptGit builds an EventGit from a Codex tool-use lifecycle event that
// reports a git operation (§16.3).
func AdaptGit(sessionID, projectID, operation string, ts time.Time) events.Event {
	return events.NewGitEvent(sessionID, projectID, operation, ts)
}

// AdaptTurnEnd builds an EventTurnEnd from a Codex turn-end lifecycle
// event's outcome (§16.4). unresolvedFailures is passed through as-is —
// mirrors internal/hooks/claude's AdaptTurnEnd for parity.
func AdaptTurnEnd(sessionID, projectID string, filesTouched []string, testState string, unresolvedFailures []string, ts time.Time) events.Event {
	return events.NewTurnEndEvent(sessionID, projectID, filesTouched, testState, unresolvedFailures, ts)
}

// AdaptSessionEnd builds an EventSessionEnd from a Codex session-end
// lifecycle event (§16.5).
func AdaptSessionEnd(sessionID, projectID string, ts time.Time) events.Event {
	return events.NewSessionEndEvent(sessionID, projectID, ts)
}

// AdaptCompact builds an EventCompact from a Codex compaction lifecycle
// event, if/when Codex exposes one (§16.6 notes this only applies "if the
// agent supports compaction hooks").
func AdaptCompact(sessionID, projectID string, ts time.Time) events.Event {
	return events.NewCompactEvent(sessionID, projectID, ts)
}
