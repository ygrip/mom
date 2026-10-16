// journal_prompt_test.go covers the "context" action journaling the prompt
// it was given.
//
// This was missing entirely, and silently. UserPromptSubmit's only
// interaction with the daemon is a "context" request, so a prompt not
// recorded there is not recorded at all while the daemon is up. Candidate
// extraction scans prompt text for trigger phrases and could therefore
// never see any — it only ever had command and error strings to work with,
// which is exactly where substring matching produces false positives.
package daemon

import (
	"context"
	"testing"

	"mom/internal/events"
	"mom/internal/journal"
)

// TestDispatchContext_JournalsPrompt proves the prompt reaches the event
// journal with its text intact and attributed to the session.
func TestDispatchContext_JournalsPrompt(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	const session = "ses_prompt"
	const prompt = "why did we drop the retry on webhook delivery"

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Session: session,
		Prompt:  prompt,
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(context): unexpected error %+v", resp.Error)
	}

	got, err := journal.NewStore(sqlDB).ListBySession(context.Background(), session)
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}

	var prompts []events.Event
	for _, ev := range got {
		if ev.Type == events.EventPrompt {
			prompts = append(prompts, ev)
		}
	}
	if len(prompts) != 1 {
		t.Fatalf("journaled %d prompt events, want exactly 1 (got %d events total)", len(prompts), len(got))
	}
	if text, _ := prompts[0].Payload["prompt"].(string); text != prompt {
		t.Errorf("journaled prompt text = %q, want %q", text, prompt)
	}
}

// TestDispatchContext_NoSession_JournalsNothing pins the one skip: an
// event with no session cannot be grouped into a turn, so every consumer
// of the journal is blind to it and the row is pure cost.
func TestDispatchContext_NoSession_JournalsNothing(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Prompt:  "a prompt with no session attached",
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(context): unexpected error %+v", resp.Error)
	}

	var n int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM events WHERE type = ?`, string(events.EventPrompt)).Scan(&n); err != nil {
		t.Fatalf("count prompt events: %v", err)
	}
	if n != 0 {
		t.Errorf("journaled %d sessionless prompt event(s), want 0", n)
	}
}

// TestDispatchContext_JournaledPromptFeedsExtraction is the end-to-end
// point of the fix: a prompt containing a trigger phrase must now be
// visible to candidate extraction, which reads the journal a turn at a
// time. Before this, the prompt half of candidate.eventText was
// unreachable in normal operation.
func TestDispatchContext_JournaledPromptFeedsExtraction(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	const session = "ses_extract"

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Session: session,
		Prompt:  "we intentionally retry webhooks for reliability",
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(context): unexpected error %+v", resp.Error)
	}

	turnEvents, err := eventsSinceLastTurnEnd(context.Background(), journal.NewStore(sqlDB), session)
	if err != nil {
		t.Fatalf("eventsSinceLastTurnEnd: %v", err)
	}

	var sawPromptText bool
	for _, ev := range turnEvents {
		if ev.Type != events.EventPrompt {
			continue
		}
		if text, _ := ev.Payload["prompt"].(string); text != "" {
			sawPromptText = true
		}
	}
	if !sawPromptText {
		t.Fatal("the turn's events carry no prompt text, so extraction still cannot see prompts")
	}
}
