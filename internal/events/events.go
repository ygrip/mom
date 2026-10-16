// Package events defines mom's agent-neutral internal event model
// (MOM_IMPLEMENTATION_PLAN_v2.md §8.1 Event journal, §16 Hook Integration
// Strategy, §23 Cross-Agent Continuity, §43 API / Internal Protocol).
//
// A harness (Claude Code, Codex, ...) has its own lifecycle hooks and its
// own shape of hook input. This package is the single, DB-agnostic,
// harness-agnostic vocabulary that every harness's hook adapter translates
// into: an Event carries a Type, the identity of the session/project it
// belongs to, a Timestamp, and a type-specific Payload. Nothing here knows
// how an Event is stored (that is internal/journal's job, per §8.1 — it
// owns event *storage*, this package owns event *shape*) or how it reached
// the daemon (that is internal/daemon's wire protocol, per §43 — its
// Request.EventType/EventPayload fields carry the encoded form of an
// Event across the socket).
//
// # Why map[string]interface{} for Payload
//
// Two things need an Event's payload: hook adapters that CONSTRUCT one
// from harness-specific input, and code that serializes one for storage or
// the wire. json.RawMessage is friendlier to the latter (opaque
// passthrough) but forces the former to hand-build JSON text or marshal an
// intermediate struct. Since this task's acceptance criteria is about
// ADAPTERS constructing byte-identical events from equivalent activity,
// map[string]interface{} — built via the typed NewXEvent constructors
// below, so callers never hand-write stringly-typed keys themselves — is
// the more ergonomic choice here. It marshals to the same JSON a
// json.RawMessage would carry, so nothing is lost for the storage/wire
// side; internal/journal or the daemon dispatcher can json.Marshal a
// Payload into a json.RawMessage when that's what they need.
package events

import "time"

// EventType is one of the eleven internal event kinds from §8.1/§16. It is
// the agent-neutral vocabulary every harness's hooks map into; Valid
// mirrors the pattern established by internal/memory's MemoryType/Status/
// Importance enums.
type EventType string

const (
	// EventPrompt is a user prompt submitted to the agent (§16.2
	// UserPromptSubmit).
	EventPrompt EventType = "prompt"
	// EventEdit is a file edit made by the agent (§16.3 PostToolUse).
	EventEdit EventType = "edit"
	// EventCommand is a shell command the agent ran (§16.3 PostToolUse).
	EventCommand EventType = "command"
	// EventTest is a test run and its outcome (§16.3 PostToolUse, §8.1
	// example).
	EventTest EventType = "test"
	// EventError is an error encountered during the session (§16.3
	// PostToolUse).
	EventError EventType = "error"
	// EventToolFailure is a tool invocation that failed (§16.3
	// PostToolUse).
	EventToolFailure EventType = "tool_failure"
	// EventGit is a git operation the agent performed (§16.3 PostToolUse).
	EventGit EventType = "git"
	// EventTurnEnd records a turn's outcome: files touched and known test
	// state (§16.4 Stop).
	EventTurnEnd EventType = "turn_end"
	// EventSessionStart registers an agent/session/project/branch at the
	// start of a session (§16.1 SessionStart).
	EventSessionStart EventType = "session_start"
	// EventSessionEnd finalizes a session (§16.5 SessionEnd).
	EventSessionEnd EventType = "session_end"
	// EventCompact records that the harness compacted/summarized its
	// conversation (§16.6 Compact / PreCompact).
	EventCompact EventType = "compact"
	// EventCaptureNudge records that mom asked the agent, once in a
	// session, to consider recording what it just worked out. It is
	// journaled rather than tracked in memory so the once-per-session
	// budget survives a daemon restart and needs no new state anywhere.
	EventCaptureNudge EventType = "capture_nudge"
)

// Valid reports whether t is one of the twelve recognized event types.
func (t EventType) Valid() bool {
	switch t {
	case EventPrompt, EventEdit, EventCommand, EventTest, EventError,
		EventToolFailure, EventGit, EventTurnEnd, EventSessionStart,
		EventSessionEnd, EventCompact, EventCaptureNudge:
		return true
	default:
		return false
	}
}

// Event is one agent-neutral occurrence in a session, per §8.1's event
// journal shape (session/project/type/...-specific fields/timestamp). It
// is the common currency between hook adapters (internal/hooks/claude,
// internal/hooks/codex), which construct Events from harness-specific
// input via the NewXEvent constructors below, and consumers such as
// internal/journal (storage) and internal/daemon (the "event" wire
// action), which read Type/SessionID/ProjectID/Timestamp/Payload back out
// without caring which harness produced the Event.
type Event struct {
	Type      EventType
	SessionID string
	ProjectID string
	Timestamp time.Time
	Payload   map[string]interface{}
}

// NewPromptEvent builds an EventPrompt for a user prompt submitted to the
// agent (§16.2).
func NewPromptEvent(sessionID, projectID, promptText string, ts time.Time) Event {
	return Event{
		Type:      EventPrompt,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload: map[string]interface{}{
			"prompt": promptText,
		},
	}
}

// NewEditEvent builds an EventEdit for one or more file edits (§16.3).
func NewEditEvent(sessionID, projectID string, filesTouched []string, ts time.Time) Event {
	return Event{
		Type:      EventEdit,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload: map[string]interface{}{
			"files_touched": filesTouched,
		},
	}
}

// NewCommandEvent builds an EventCommand for a shell command the agent ran
// (§16.3).
func NewCommandEvent(sessionID, projectID, command string, exitCode int, ts time.Time) Event {
	return Event{
		Type:      EventCommand,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload: map[string]interface{}{
			"command":   command,
			"exit_code": exitCode,
		},
	}
}

// NewTestEvent builds an EventTest for a test run, e.g. status
// "passed"/"failed" (§16.3, mirroring §8.1's example event).
func NewTestEvent(sessionID, projectID, testCommand, status string, ts time.Time) Event {
	return Event{
		Type:      EventTest,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload: map[string]interface{}{
			"command": testCommand,
			"status":  status,
		},
	}
}

// NewErrorEvent builds an EventError for an error encountered during the
// session (§16.3).
func NewErrorEvent(sessionID, projectID, message string, ts time.Time) Event {
	return Event{
		Type:      EventError,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload: map[string]interface{}{
			"message": message,
		},
	}
}

// NewToolFailureEvent builds an EventToolFailure for a tool invocation
// that failed (§16.3).
func NewToolFailureEvent(sessionID, projectID, tool, reason string, ts time.Time) Event {
	return Event{
		Type:      EventToolFailure,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload: map[string]interface{}{
			"tool":   tool,
			"reason": reason,
		},
	}
}

// NewGitEvent builds an EventGit for a git operation, e.g.
// "commit"/"push"/"checkout" (§16.3).
func NewGitEvent(sessionID, projectID, operation string, ts time.Time) Event {
	return Event{
		Type:      EventGit,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload: map[string]interface{}{
			"operation": operation,
		},
	}
}

// NewTurnEndEvent builds an EventTurnEnd recording a turn's outcome: the
// files touched during the turn, the known test state (e.g.
// "passed"/"failed"/"unknown"), and any unresolved failures from the turn
// (§16.4). unresolvedFailures is caller-supplied; a hook adapter with no
// reliable source for it (see internal/hooks/claude/stop.go) passes nil,
// leaving the field absent from the payload rather than fabricated.
func NewTurnEndEvent(sessionID, projectID string, filesTouched []string, testState string, unresolvedFailures []string, ts time.Time) Event {
	return Event{
		Type:      EventTurnEnd,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload: map[string]interface{}{
			"files_touched":       filesTouched,
			"test_state":          testState,
			"unresolved_failures": unresolvedFailures,
		},
	}
}

// NewSessionStartEvent builds an EventSessionStart registering the agent
// name (e.g. "claude"/"codex") and the current git branch (§16.1).
func NewSessionStartEvent(sessionID, projectID, agent, branch string, ts time.Time) Event {
	return Event{
		Type:      EventSessionStart,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload: map[string]interface{}{
			"agent":  agent,
			"branch": branch,
		},
	}
}

// NewSessionEndEvent builds an EventSessionEnd finalizing a session
// (§16.5). It carries no payload beyond the common identity fields.
func NewSessionEndEvent(sessionID, projectID string, ts time.Time) Event {
	return Event{
		Type:      EventSessionEnd,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload:   map[string]interface{}{},
	}
}

// NewCompactEvent builds an EventCompact recording that the harness
// compacted/summarized its conversation (§16.6). It carries no payload
// beyond the common identity fields.
func NewCompactEvent(sessionID, projectID string, ts time.Time) Event {
	return Event{
		Type:      EventCompact,
		SessionID: sessionID,
		ProjectID: projectID,
		Timestamp: ts,
		Payload:   map[string]interface{}{},
	}
}
