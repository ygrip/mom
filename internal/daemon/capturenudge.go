// capturenudge.go decides when mom should ask the agent to record what it
// just worked out — the capture problem, approached from the opposite
// direction to extraction.
//
// mom's existing capture path is deterministic extraction: scan a turn's
// events for a handful of trigger phrases and draft candidate memories
// from them. That path is off by default and, on the evidence, earns its
// default — it matches raw substrings, uses the matched text verbatim as
// the summary, and produces candidates nobody reviews.
//
// This is the other approach. The agent is already a model that just did
// the work and holds the reasoning; it can write a far better memory than
// a substring scan can, and it has mom_remember to write it with. What it
// lacks is the prompt to do so at the moment the knowledge exists. So mom
// detects the signal and asks, rather than trying to author the memory
// itself.
//
// Two constraints shape everything here:
//
//   - The Stop hook cannot inject context (Claude Code uses its output for
//     blocking decisions only), so the natural turn boundary is unusable
//     and the nudge has to ride out on PostToolUse instead.
//   - An assistant that repeatedly asks the agent to write things down is
//     worse than one that never asks. The budget is therefore one nudge
//     per session, enforced by journaling an EventCaptureNudge and
//     refusing to emit a second while one exists for that session.
package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"mom/internal/candidate"
	"mom/internal/events"
	"mom/internal/journal"
)

// captureNudge returns the one-line nudge to surface to the agent, or ""
// when there is nothing worth asking about (the overwhelmingly common
// case).
//
// Every failure path returns "": a nudge is an optional courtesy riding on
// an event that has already been journaled successfully, and nothing about
// it justifies failing, delaying, or complicating that write.
func captureNudge(ctx context.Context, store *journal.Store, session string, typ events.EventType, projectID string, now time.Time) string {
	if strings.TrimSpace(session) == "" {
		return ""
	}

	// Cheap gate first. A turn's worth of events is only worth loading
	// when the event that just arrived could actually complete the signal,
	// which is the "…-> passing test" end of the fail/edit/pass sequence
	// and nothing else. Every other tool call — the vast
	// majority — costs nothing.
	if typ != events.EventTest {
		return ""
	}

	turnEvents, err := eventsSinceLastTurnEnd(ctx, store, session)
	if err != nil {
		return ""
	}

	signal := captureSignal(turnEvents)
	if signal == "" {
		return ""
	}

	// The budget check runs last, after a signal is already established,
	// so the common no-signal path never pays for it.
	nudged, err := sessionAlreadyNudged(ctx, store, session)
	if err != nil || nudged {
		return ""
	}

	// Journal the nudge before returning it. If this write fails, say
	// nothing at all rather than emit a nudge whose budget was never
	// recorded — an un-budgeted nudge would repeat on every subsequent
	// test event for the rest of the session, which is precisely the
	// failure mode worth avoiding.
	ev := events.Event{
		Type:      events.EventCaptureNudge,
		SessionID: session,
		ProjectID: projectID,
		Timestamp: now,
		Payload:   map[string]interface{}{"signal": signal},
	}
	if err := store.WriteEvent(ctx, ev); err != nil {
		return ""
	}

	return fmt.Sprintf("[MOM] %s. If that settled something durable — a decision and why, "+
		"a constraint, an approach ruled out — record it with mom_remember so the next "+
		"session starts from it. If it did not, ignore this.", signal)
}

// captureSignal describes what in turnEvents is worth remembering, or ""
// when nothing is.
//
// There is exactly one signal: a failing test, an edit, and then the same
// test passing again.
// That sequence is structural — it is a claim about what happened, not
// about what anybody wrote — which is what makes it trustworthy enough to
// interrupt an agent over.
//
// Trigger-phrase matching ("root cause was", "must not", "reverted
// because", …) was tried here and removed. Two things were wrong with it:
//
//   - The scan is plain case-insensitive substring containment, so it
//     fires on a phrase that merely appears in text rather than one
//     somebody meant. Observed live: a shell command that happened to
//     contain the words "must not" as data triggered a nudge.
//   - The phrases were only ever going to match prompt text, and prompt
//     text does not reach the journal. UserPromptSubmit routes through the
//     "context" action, which journals nothing; a prompt event is written
//     only by the recovery path, when the daemon was unreachable. So the
//     scan could see command, error and tool-failure text — precisely the
//     incidental, quoted, machine-generated strings it is worst at — and
//     never the deliberate human sentence it was designed for.
//
// The phrase scan still has a home in candidate.Extract, where a false
// positive costs a reviewable draft rather than an interruption. It does
// not belong on a path that talks to the agent directly.
func captureSignal(turnEvents []events.Event) string {
	if evidence := candidate.TestBackedEvidence(turnEvents); evidence != "" {
		return "a failing test now passes after your changes"
	}
	return ""
}

// sessionAlreadyNudged reports whether session has already received its
// one nudge.
func sessionAlreadyNudged(ctx context.Context, store *journal.Store, session string) (bool, error) {
	all, err := store.ListBySession(ctx, session)
	if err != nil {
		return false, err
	}
	for _, ev := range all {
		if ev.Type == events.EventCaptureNudge {
			return true, nil
		}
	}
	return false, nil
}
