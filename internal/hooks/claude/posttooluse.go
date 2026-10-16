// posttooluse.go implements the Claude Code PostToolUse hook
// (MOM_IMPLEMENTATION_PLAN_v2.md §16.3): cheap, structured journaling of
// tool activity — file edits, shell commands, tests, errors, tool
// failures, and git actions — via the daemon's "event" action. Per §16.3's
// explicit rule ("Do not invoke an LLM after every tool use"), and per
// this hook's own cheapness requirement, RunPostToolUse does no retrieval
// and no LLM call: it classifies the tool activity with plain string/JSON
// inspection, builds one internal/events.Event via the existing AdaptX
// adapters (adapter.go), and makes one daemon call with the same
// hookTimeout every other hook in this package uses. §17's fail-open
// policy governs every failure path: an unreachable/rejecting daemon
// falls back to §18's recovery journal, and this hook always returns nil.
//
// # Stdin/stdout contract (top-level fields CONFIRMED — mom-1ck.8)
//
// Verified against https://code.claude.com/docs/en/hooks and independently
// cross-checked real captured payloads: Claude Code invokes PostToolUse
// with session_id, transcript_path, cwd, hook_event_name, tool_name,
// tool_input, and tool_response (not "tool_result") — this file's
// top-level field names match exactly. tool_input/tool_response's
// internal shape genuinely varies per tool (e.g. a real Edit's
// tool_response is {"filePath": "...", "success": true}, not the
// exit-code/error-shaped fields this file's Bash-branch heuristics look
// for), so the per-tool classification below remains best-effort by
// necessity — this is inherent to a per-tool-varying payload, not an
// unverified field-name guess. It assumes, but does not have byte-exact
// documentation confirming, that a single JSON object on stdin is shaped
// roughly like:
//
//	{
//	  "session_id": "...", "cwd": "...",
//	  "tool_name": "Edit",
//	  "tool_input": { "file_path": "...", ... },
//	  "tool_response": { ... }
//	}
//
// with "tool_input"/"tool_response" varying in shape by tool (a Bash tool
// carries "command" in tool_input and stdout/stderr/exit-code-shaped
// fields in tool_response; an Edit/Write/MultiEdit/NotebookEdit tool
// carries a "file_path" or "notebook_path" in tool_input; some payload
// shapes may additionally carry a top-level "is_error"/"error" — the tool
// invocation itself failing, as distinct from a tool "succeeding" at
// running a command that itself failed). Parsing is deliberately
// permissive throughout: any field of any type decodes to the zero value
// or is skipped rather than erroring, so this hook tolerates whatever the
// real payload's full shape turns out to be.
//
// # Classification heuristic
//
// classifyToolActivity below picks exactly one internal/events.EventType
// per invocation, in this priority order:
//
//  1. tool_name is one of Edit/Write/MultiEdit/NotebookEdit → EventEdit,
//     with files_touched taken from tool_input's file_path/notebook_path.
//  2. tool_name is Bash/Shell → inspect the command text:
//     a. starts with "git " → EventGit, operation = the git subcommand
//     (e.g. "commit", "push").
//     b. otherwise looks like a test-runner invocation (a substring match
//     against a small fixed list: "test", "pytest", "jest", "vitest",
//     "rspec", "phpunit" — deliberately broad since "go test"/"npm
//     test"/"mvn test"/"cargo test"/"gradle test" all contain "test")
//     → EventTest, status "passed"/"failed" derived from tool_response's
//     exit code / error indicators.
//     c. otherwise → EventCommand, exit_code best-effort extracted from
//     tool_response (an explicit exit_code/exitCode/code field, else 1
//     if an error indicator is present, else 0).
//  3. Any other tool_name, if the payload signals the tool invocation
//     itself failed (a top-level is_error/error, or an "error" key inside
//     tool_response) → EventToolFailure {tool: tool_name, reason}.
//  4. A failure signal with no tool_name at all → EventError {message}.
//  5. Otherwise (a read-only tool — Read, Grep, Glob, WebFetch, Task, ...
//     — with no failure signal) → nothing worth journaling; RunPostToolUse
//     makes no daemon call at all for this invocation.
//
// This is a best-effort classification, not a byte-exact mapping to
// Claude Code's real tool taxonomy (which is not pinned down anywhere
// this file could verify against at authoring time); it is intentionally
// centralized in one function so it can be tightened later without
// touching RunPostToolUse's daemon-call plumbing.
package claude

import (
	"encoding/json"
	"io"
	"strings"
	"time"

	"mom/internal/config"
	"mom/internal/events"
)

// postToolUseInput is a permissive parse of PostToolUse's stdin JSON — see
// this file's package doc comment for the field-set assumption.
type postToolUseInput struct {
	SessionID    string          `json:"session_id"`
	CWD          string          `json:"cwd"`
	ToolName     string          `json:"tool_name"`
	ToolInput    json.RawMessage `json:"tool_input"`
	ToolResponse json.RawMessage `json:"tool_response"`
	IsError      bool            `json:"is_error"`
	Error        string          `json:"error"`
}

// testCommandMarkers is the fixed, deliberately broad substring list
// classifyToolActivity uses to recognize a test-runner invocation among
// Bash commands — see the package doc comment's step 2b.
var testCommandMarkers = []string{"test", "pytest", "jest", "vitest", "rspec", "phpunit"}

// RunPostToolUse implements the "mom hook claude post-tool-use" command
// body. It always returns nil: per §17, this hook must never block or
// fail a tool call's completion regardless of mom's own health.
func RunPostToolUse(stdin io.Reader, stdout, stderr io.Writer) error {
	var in postToolUseInput
	// A malformed or empty stdin payload decodes to the zero value here
	// (the decode error is deliberately ignored, not propagated), which
	// classifyToolActivity handles safely by finding nothing to classify.
	_ = json.NewDecoder(stdin).Decode(&in)

	ev, ok := classifyToolActivity(in, time.Now())
	if !ok {
		// A read-only tool with no failure signal: nothing to journal,
		// and per §16.3 nothing worth a daemon round trip over.
		return nil
	}

	paths, err := config.NewPaths()
	if err != nil {
		return nil
	}

	resp, ok := sendEventResp(paths, ev, "claude", in.CWD, in.SessionID)
	if !ok {
		writeRecoveryEvent(paths.RecoveryDir, string(ev.Type), in.SessionID, in.CWD, ev.Payload)
		return nil
	}

	// At most one nudge exists per session (see the daemon's
	// capturenudge.go); on every other tool call this is empty and the
	// hook stays silent.
	if nudge := strings.TrimSpace(resp.Nudge); nudge != "" {
		writeAdditionalContext(stdout, "PostToolUse", nudge)
	}
	return nil
}

// classifyToolActivity applies this file's classification heuristic (see
// package doc comment) to in, returning the Event to journal and true, or
// a zero Event and false when nothing in this invocation is worth
// journaling.
func classifyToolActivity(in postToolUseInput, ts time.Time) (events.Event, bool) {
	toolName := strings.TrimSpace(in.ToolName)
	toolInput := decodeJSONMap(in.ToolInput)
	toolResponse := decodeJSONMap(in.ToolResponse)

	switch toolName {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		return AdaptEdit(in.SessionID, "", filesFromToolInput(toolInput), ts), true

	case "Bash", "Shell":
		command := stringField(toolInput, "command")
		trimmed := strings.TrimSpace(command)
		switch {
		case strings.HasPrefix(trimmed, "git "):
			return AdaptGit(in.SessionID, "", gitOperation(trimmed), ts), true
		case looksLikeTestCommand(trimmed):
			status := "passed"
			if commandFailed(toolResponse) {
				status = "failed"
			}
			return AdaptTest(in.SessionID, "", command, status, ts), true
		default:
			return AdaptCommand(in.SessionID, "", command, exitCodeFrom(toolResponse), ts), true
		}
	}

	if failed, reason := failureSignal(in, toolResponse); failed {
		if toolName != "" {
			return AdaptToolFailure(in.SessionID, "", toolName, reason, ts), true
		}
		return AdaptError(in.SessionID, "", reason, ts), true
	}

	return events.Event{}, false
}

// decodeJSONMap best-effort decodes raw into a map[string]interface{}. Any
// decode failure (including raw being empty, not an object, or absent
// entirely) yields nil rather than an error — every helper below already
// treats a nil map as "no fields present".
func decodeJSONMap(raw json.RawMessage) map[string]interface{} {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]interface{}
	_ = json.Unmarshal(raw, &m)
	return m
}

// stringField reads key from m as a string, or "" if m is nil, key is
// absent, or its value is not a string.
func stringField(m map[string]interface{}, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// filesFromToolInput extracts the file path(s) touched by an Edit/Write/
// MultiEdit/NotebookEdit tool call from its tool_input. Claude Code's
// edit-shaped tools carry a single "file_path" (or "notebook_path" for
// NotebookEdit) rather than an array, so this yields at most one entry —
// AdaptEdit's []string parameter accommodates a harness that ever batches
// several paths into one call.
func filesFromToolInput(toolInput map[string]interface{}) []string {
	if fp := stringField(toolInput, "file_path"); fp != "" {
		return []string{fp}
	}
	if fp := stringField(toolInput, "notebook_path"); fp != "" {
		return []string{fp}
	}
	return nil
}

// gitOperation extracts the git subcommand (e.g. "commit", "push") from a
// command string already known to start with "git ". Falls back to the
// trimmed command itself if it somehow has no subcommand token (defensive
// only; strings.HasPrefix(trimmed, "git ") at the call site guarantees at
// least one space).
func gitOperation(trimmedCommand string) string {
	fields := strings.Fields(trimmedCommand)
	if len(fields) >= 2 {
		return fields[1]
	}
	return trimmedCommand
}

// looksLikeTestCommand reports whether command looks like a test-runner
// invocation, via the broad substring match documented in the package doc
// comment's step 2b.
func looksLikeTestCommand(command string) bool {
	lower := strings.ToLower(command)
	for _, marker := range testCommandMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// exitCodeFrom best-effort extracts a numeric exit code from a Bash tool's
// tool_response, checking a few plausibly-named fields in order. Falls
// back to 1 if the response otherwise signals failure, else 0.
func exitCodeFrom(toolResponse map[string]interface{}) int {
	for _, key := range []string{"exit_code", "exitCode", "code"} {
		if v, ok := numberField(toolResponse, key); ok {
			return v
		}
	}
	if commandFailed(toolResponse) {
		return 1
	}
	return 0
}

// numberField reads key from m as an int (JSON numbers decode to
// float64), reporting whether it was present and numeric.
func numberField(m map[string]interface{}, key string) (int, bool) {
	if m == nil {
		return 0, false
	}
	f, ok := m[key].(float64)
	if !ok {
		return 0, false
	}
	return int(f), true
}

// commandFailed reports whether a Bash tool's tool_response signals
// failure via an explicit error indicator (an "error" key, or a boolean
// "is_error"/"success:false"), independent of any exit-code field.
func commandFailed(toolResponse map[string]interface{}) bool {
	failed, _ := failureSignal(postToolUseInput{}, toolResponse)
	return failed
}

// failureSignal reports whether either the top-level hook input in or its
// (already-decoded) toolResponse map signals that the tool invocation
// itself failed, and a best-effort human-readable reason. Checked, in
// order: in.IsError/in.Error (a top-level failure signal Claude Code may
// attach to the whole hook payload), then an "error" key inside
// toolResponse (string or truthy value), then a boolean "is_error" key
// inside toolResponse.
func failureSignal(in postToolUseInput, toolResponse map[string]interface{}) (bool, string) {
	if in.IsError {
		return true, in.Error
	}
	if strings.TrimSpace(in.Error) != "" {
		return true, in.Error
	}
	if toolResponse == nil {
		return false, ""
	}
	if v, ok := toolResponse["error"]; ok {
		if s, ok := v.(string); ok && s != "" {
			return true, s
		}
		if b, ok := v.(bool); ok && b {
			return true, ""
		}
	}
	if b, ok := toolResponse["is_error"].(bool); ok && b {
		return true, stringField(toolResponse, "message")
	}
	return false, ""
}
