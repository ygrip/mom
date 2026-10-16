// capturenudge_test.go covers when mom asks the agent to record something
// and, just as importantly, when it stays quiet. The second half matters
// more: a nudge that fires often is worse than no nudge at all, so the
// budget and the gates need tests that fail loudly if they erode.
package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"mom/internal/config"
	"mom/internal/events"
)

// dispatchEventResp is dispatchOrFail with the Response kept, for the
// tests that assert on Response.Nudge.
func dispatchEventResp(t *testing.T, sqlDB *sql.DB, cfg *config.Config, session string, evType events.EventType, payload string) Response {
	t.Helper()
	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version:      CurrentVersion,
		Action:       ActionEvent,
		Session:      session,
		EventType:    string(evType),
		EventPayload: json.RawMessage(payload),
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(%s): unexpected error %+v", evType, resp.Error)
	}
	return resp
}

// TestCaptureNudge_TestBackedEvidence_NudgesOncePerSession is the core
// behavior: a failing test, an edit, and the same test passing is the
// clearest evidence a turn produced real knowledge, so mom asks — exactly
// once, no matter how many more such sequences the session contains.
func TestCaptureNudge_TestBackedEvidence_NudgesOncePerSession(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	const session = "ses_nudge"

	dispatchEventResp(t, sqlDB, cfg, session, events.EventTest, `{"command":"go test ./...","status":"failed"}`)
	dispatchEventResp(t, sqlDB, cfg, session, events.EventEdit, `{"file":"internal/daemon/dispatch.go"}`)
	resp := dispatchEventResp(t, sqlDB, cfg, session, events.EventTest, `{"command":"go test ./...","status":"passed"}`)

	if resp.Nudge == "" {
		t.Fatal("a fail -> edit -> pass sequence produced no nudge")
	}
	if !strings.Contains(resp.Nudge, "mom_remember") {
		t.Errorf("nudge does not name the tool to call: %q", resp.Nudge)
	}

	// A second qualifying sequence in the same session must stay silent.
	dispatchEventResp(t, sqlDB, cfg, session, events.EventTest, `{"command":"go vet ./...","status":"failed"}`)
	dispatchEventResp(t, sqlDB, cfg, session, events.EventEdit, `{"file":"internal/daemon/server.go"}`)
	again := dispatchEventResp(t, sqlDB, cfg, session, events.EventTest, `{"command":"go vet ./...","status":"passed"}`)

	if again.Nudge != "" {
		t.Errorf("session was nudged a second time: %q", again.Nudge)
	}
}

// TestCaptureNudge_SeparateSessionsEachGetOne proves the budget is
// per-session rather than global — a new session starts with its own
// allowance.
func TestCaptureNudge_SeparateSessionsEachGetOne(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	nudgeSession := func(session string) string {
		dispatchEventResp(t, sqlDB, cfg, session, events.EventTest, `{"command":"go test ./...","status":"failed"}`)
		dispatchEventResp(t, sqlDB, cfg, session, events.EventEdit, `{"file":"main.go"}`)
		return dispatchEventResp(t, sqlDB, cfg, session, events.EventTest, `{"command":"go test ./...","status":"passed"}`).Nudge
	}

	if got := nudgeSession("ses_a"); got == "" {
		t.Error("first session got no nudge")
	}
	if got := nudgeSession("ses_b"); got == "" {
		t.Error("second session got no nudge; the budget should be per-session")
	}
}

// TestCaptureNudge_OrdinaryToolActivity_StaysSilent is the case that
// decides whether this feature is tolerable: a turn of ordinary edits and
// passing tests, with nothing learned, must produce nothing.
func TestCaptureNudge_OrdinaryToolActivity_StaysSilent(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	const session = "ses_quiet"

	dispatchEventResp(t, sqlDB, cfg, session, events.EventEdit, `{"file":"README.md"}`)
	dispatchEventResp(t, sqlDB, cfg, session, events.EventCommand, `{"command":"ls"}`)
	resp := dispatchEventResp(t, sqlDB, cfg, session, events.EventTest, `{"command":"go test ./...","status":"passed"}`)

	if resp.Nudge != "" {
		t.Errorf("ordinary activity produced a nudge: %q", resp.Nudge)
	}
}

// TestCaptureNudge_NonSignalEventTypesSkipTheScan pins the cheap gate:
// only a test result can complete the signal, so the constant stream of
// edits and commands must not trigger the per-turn event scan at all.
func TestCaptureNudge_NonSignalEventTypesSkipTheScan(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	const session = "ses_gate"

	resp := dispatchEventResp(t, sqlDB, cfg, session, events.EventCommand,
		`{"command":"git revert abc123"}`)

	if resp.Nudge != "" {
		t.Errorf("a command event produced a nudge; only test events should be evaluated: %q", resp.Nudge)
	}
}

// TestCaptureNudge_TriggerPhraseInEventText_StaysSilent is the regression
// test for a nudge that fired on text nobody meant.
//
// Trigger phrases used to be a second nudge signal, matched by plain
// substring containment over a turn's event text. That fires on a phrase
// that merely appears rather than one somebody meant: observed live, a
// shell command containing the words "must not" as data produced a nudge.
// Nudges interrupt the agent, so the bar for one is evidence about what
// happened, not a string match.
func TestCaptureNudge_TriggerPhraseInEventText_StaysSilent(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	const session = "ses_phrase"

	// Both event types that carry free text, both quoting trigger phrases
	// incidentally, exactly as a real tool would.
	//
	// Every response is asserted, not just the last: the once-per-session
	// budget means a nudge emitted on the first event would leave later
	// ones empty, so checking only the end of the sequence would pass
	// against the very behavior this test exists to catch.
	failure := dispatchEventResp(t, sqlDB, cfg, session, events.EventToolFailure,
		`{"tool":"Bash","reason":"root cause was the daemon holding a stale socket"}`)
	if failure.Nudge != "" {
		t.Errorf("a trigger phrase in a tool-failure reason produced a nudge: %q", failure.Nudge)
	}

	command := dispatchEventResp(t, sqlDB, cfg, session, events.EventCommand,
		`{"command":"echo 'this must not happen' >> notes.txt"}`)
	if command.Nudge != "" {
		t.Errorf("a trigger phrase quoted in a shell command produced a nudge: %q", command.Nudge)
	}

	test := dispatchEventResp(t, sqlDB, cfg, session, events.EventTest,
		`{"command":"go test ./...","status":"passed"}`)
	if test.Nudge != "" {
		t.Errorf("a passing test after trigger-phrase text produced a nudge: %q", test.Nudge)
	}
}

// TestCaptureNudge_PassingTestWithNoPriorFailure_StaysSilent guards the
// edge of the one remaining signal: a test that simply passes proves
// nothing was learned. Only the fail -> edit -> pass sequence does.
func TestCaptureNudge_PassingTestWithNoPriorFailure_StaysSilent(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	const session = "ses_pass_only"

	dispatchEventResp(t, sqlDB, cfg, session, events.EventEdit, `{"file":"main.go"}`)
	resp := dispatchEventResp(t, sqlDB, cfg, session, events.EventTest,
		`{"command":"go test ./...","status":"passed"}`)

	if resp.Nudge != "" {
		t.Errorf("a passing test with no prior failure produced a nudge: %q", resp.Nudge)
	}
}
