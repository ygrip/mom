// posttooluse.go implements Codex's PostToolUse hook equivalent
// (MOM_IMPLEMENTATION_PLAN_v2.md §16.3): cheap, structured journaling of
// what a tool call did (edit/command/test/error/tool_failure/git) via the
// daemon's "event" action. §16.3 is explicit that this must stay cheap —
// "do not invoke an LLM after every tool use" — so this hook does no
// interpretation beyond picking the event_type the daemon should file the
// payload under; internal/journal (server-side) owns actually
// understanding the payload shape per event type.
//
// # Stdin contract (ASSUMPTION — flagged for verification, same caveat as
// sessionstart.go and userpromptsubmit.go)
//
// This assumes stdin is one JSON object:
//
//	{"session_id":"...","cwd":"...","event_type":"edit","payload":{...}}
//
// event_type is expected to already be one of §8.1's known kinds (edit,
// command, test, error, tool_failure, git) — mirroring
// daemon.Request.EventType, which this hook passes straight through
// without inventing its own taxonomy. This is deliberate: Codex's real
// tool-call payload shape is unknown, but event_type/payload are Mom's
// own conceptual naming (not Codex's), so whatever eventually drives
// Codex's real hook wiring is expected to set event_type itself rather
// than this hook guessing it from a raw tool name. A missing/empty
// event_type means there is nothing this hook recognizes to journal, so
// it is a no-op (still returns nil, never an error).
//
// As of authoring time the daemon's "event" action is not yet wired to
// real journaling (internal/daemon/dispatch.go returns a "not_implemented"
// ProtocolError for it) — that is a separate, in-flight piece of work.
// This hook's job stops at "build and send the right Request"; it does
// not depend on server-side persistence to behave correctly (§17
// fail-open applies the same way regardless of whether "event" is a stub
// or fully wired).
package codex

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"mom/internal/config"
	"mom/internal/daemon"
)

// postToolUseInput is a permissive parse of PostToolUse's stdin JSON —
// see this file's package doc comment for the field-set assumption.
type postToolUseInput struct {
	SessionID string          `json:"session_id"`
	CWD       string          `json:"cwd"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

// RunPostToolUse implements the "mom hook codex post-tool-use" command
// body. It always returns nil: per §17, this hook must never block or
// fail a Codex tool call regardless of mom's own health.
func RunPostToolUse(stdin io.Reader, stdout, stderr io.Writer) error {
	var in postToolUseInput
	// Malformed/empty stdin decodes to the zero value (decode error
	// deliberately ignored); an empty EventType is handled by the early
	// return below rather than ever reaching the daemon.
	_ = json.NewDecoder(stdin).Decode(&in)

	eventType := strings.TrimSpace(in.EventType)
	if eventType == "" {
		return nil
	}

	paths, err := config.NewPaths()
	if err != nil {
		// No socket path to even try, no recovery dir to journal to;
		// fail open (§17).
		return nil
	}

	req := daemon.Request{
		Version:      daemon.CurrentVersion,
		Action:       daemon.ActionEvent,
		Agent:        "codex",
		CWD:          in.CWD,
		Session:      in.SessionID,
		EventType:    eventType,
		EventPayload: in.Payload,
	}

	// TryContext's ok=false is a connectivity failure only. A connected
	// daemon that answers with a protocol error (e.g. today's
	// "not_implemented" stub for "event") is not a recovery case: the
	// daemon was reached, so there is nothing further this hook can or
	// should do about how it chose to respond.
	if _, ok := daemon.TryContext(context.Background(), paths.SocketPath, req, hookTimeout); !ok {
		// Carry the event's own payload into the journal rather than
		// dropping it: a recovered post-tool event with no payload is
		// only a timeline entry, and candidate extraction reads exactly
		// these fields. A payload that will not decode into an object is
		// simply omitted (nil), never a reason to skip the write.
		var payload map[string]interface{}
		if len(in.Payload) > 0 {
			_ = json.Unmarshal(in.Payload, &payload)
		}
		writeRecoveryEvent(paths.RecoveryDir, eventType, in.SessionID, in.CWD, payload)
	}

	return nil
}
