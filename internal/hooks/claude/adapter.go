// Package claude is the Claude Code hook adapter: it translates Claude
// Code's harness-specific hook lifecycle (SessionStart, UserPromptSubmit,
// PostToolUse, Stop, SessionEnd, PreCompact — MOM_IMPLEMENTATION_PLAN_v2.md
// §16.1-§16.6) into mom's agent-neutral internal/events.Event model.
//
// Reading real hook stdin JSON and calling the daemon over its socket is
// separate, later work (mom-1ck.2, mom-1ck.4): as of this file, no such
// wiring exists yet in this package (NewCommand below still just reports
// "not yet implemented"). What this file establishes is the ADAPTER
// pattern itself — one function per event type, each a thin translation
// from Claude-shaped input to an internal/events.Event constructor — so
// that mom-1ck.2/.4 have a place to plug real hook input in, and so that
// internal/hooks/codex's adapter of the same shape can be checked for
// producing byte-identical events from equivalent activity (this task's
// acceptance criterion).
package claude

import (
	"time"

	"mom/internal/events"
)

// AdaptSessionStart builds an EventSessionStart from a Claude Code
// SessionStart hook's session id, detected project id, agent name, and
// detected git branch (§16.1).
func AdaptSessionStart(sessionID, projectID, agent, branch string, ts time.Time) events.Event {
	return events.NewSessionStartEvent(sessionID, projectID, agent, branch, ts)
}

// AdaptPrompt builds an EventPrompt from a Claude Code UserPromptSubmit
// hook's prompt text (§16.2).
func AdaptPrompt(sessionID, projectID, promptText string, ts time.Time) events.Event {
	return events.NewPromptEvent(sessionID, projectID, promptText, ts)
}

// AdaptEdit builds an EventEdit from a Claude Code PostToolUse hook that
// reports a file edit (§16.3).
func AdaptEdit(sessionID, projectID string, filesTouched []string, ts time.Time) events.Event {
	return events.NewEditEvent(sessionID, projectID, filesTouched, ts)
}

// AdaptCommand builds an EventCommand from a Claude Code PostToolUse hook
// that reports a shell command (§16.3).
func AdaptCommand(sessionID, projectID, command string, exitCode int, ts time.Time) events.Event {
	return events.NewCommandEvent(sessionID, projectID, command, exitCode, ts)
}

// AdaptTest builds an EventTest from a Claude Code PostToolUse hook that
// reports a test run (§16.3).
func AdaptTest(sessionID, projectID, testCommand, status string, ts time.Time) events.Event {
	return events.NewTestEvent(sessionID, projectID, testCommand, status, ts)
}

// AdaptError builds an EventError from a Claude Code PostToolUse hook that
// reports an error (§16.3).
func AdaptError(sessionID, projectID, message string, ts time.Time) events.Event {
	return events.NewErrorEvent(sessionID, projectID, message, ts)
}

// AdaptToolFailure builds an EventToolFailure from a Claude Code
// PostToolUse hook that reports a failed tool invocation (§16.3).
func AdaptToolFailure(sessionID, projectID, tool, reason string, ts time.Time) events.Event {
	return events.NewToolFailureEvent(sessionID, projectID, tool, reason, ts)
}

// AdaptGit builds an EventGit from a Claude Code PostToolUse hook that
// reports a git operation (§16.3).
func AdaptGit(sessionID, projectID, operation string, ts time.Time) events.Event {
	return events.NewGitEvent(sessionID, projectID, operation, ts)
}

// AdaptTurnEnd builds an EventTurnEnd from a Claude Code Stop hook's turn
// outcome (§16.4). unresolvedFailures is passed through as-is — see
// events.NewTurnEndEvent's doc comment on why callers with no reliable
// source pass nil.
func AdaptTurnEnd(sessionID, projectID string, filesTouched []string, testState string, unresolvedFailures []string, ts time.Time) events.Event {
	return events.NewTurnEndEvent(sessionID, projectID, filesTouched, testState, unresolvedFailures, ts)
}

// AdaptSessionEnd builds an EventSessionEnd from a Claude Code SessionEnd
// hook (§16.5).
func AdaptSessionEnd(sessionID, projectID string, ts time.Time) events.Event {
	return events.NewSessionEndEvent(sessionID, projectID, ts)
}

// AdaptCompact builds an EventCompact from a Claude Code PreCompact hook
// (§16.6).
func AdaptCompact(sessionID, projectID string, ts time.Time) events.Event {
	return events.NewCompactEvent(sessionID, projectID, ts)
}
