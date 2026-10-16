package codex

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"mom/internal/memory"
)

// seedMemory creates a verified, globally-scoped memory whose title and
// summary both repeat term, so a "context" query for term reliably clears
// the default minimum relevance score. Mirrors internal/hooks/claude's
// own helper of the same name/shape.
func seedMemory(t *testing.T, sqlDB *sql.DB, id, term string) {
	t.Helper()
	store := memory.NewStore(sqlDB)
	m := &memory.Memory{
		ID:      id,
		Type:    memory.TypeDecision,
		Status:  memory.StatusVerified,
		Title:   term + " " + term,
		Summary: term + " " + term + " summary",
	}
	if err := store.Create(context.Background(), m); err != nil {
		t.Fatalf("seed memory %q: %v", id, err)
	}
}

// TestRunUserPromptSubmit_WithDaemonAndMatch_EmitsNonEmptyContext covers
// (c): against a real daemon with a seeded memory matching the prompt
// text, RunUserPromptSubmit writes the rendered "[MOM]" context block to
// stdout — the same memory retrieval Claude's hook gets, proving project
// identity/context assembly is agent-neutral.
func TestRunUserPromptSubmit_WithDaemonAndMatch_EmitsNonEmptyContext(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)
	seedMemory(t, sqlDB, "D001", "narwhal")

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_1","cwd":%q,"prompt":"narwhal"}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunUserPromptSubmit(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunUserPromptSubmit returned error: %v", err)
	}
	if stdout.Len() == 0 {
		t.Fatal("RunUserPromptSubmit produced empty stdout for a prompt matching a seeded memory")
	}
	if !strings.Contains(stdout.String(), "D001") {
		t.Errorf("stdout does not mention seeded memory D001: %q", stdout.String())
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunUserPromptSubmit wrote a recovery event despite a healthy daemon")
	}
}

// TestRunUserPromptSubmit_NoDaemon_FailsOpenWithEmptyContextEnvelope covers
// (d): with no daemon listening, RunUserPromptSubmit returns nil (never
// blocks or fails prompt submission) and still writes the empty-content
// JSON envelope — never zero bytes, which is what one Codex build was
// observed to reject outright.
func TestRunUserPromptSubmit_NoDaemon_FailsOpenWithEmptyContextEnvelope(t *testing.T) {
	paths := setHookXDGEnv(t) // no daemon started.

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_2","cwd":%q,"prompt":"fix the selenium grid"}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunUserPromptSubmit(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunUserPromptSubmit returned error with no daemon running: %v", err)
	}
	assertEmptyContextEnvelope(t, stdout.Bytes(), "UserPromptSubmit")
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 1 {
		t.Errorf("recovery file count = %d, want exactly 1 after a daemon-unreachable UserPromptSubmit", got)
	}
}

// TestRunUserPromptSubmit_NoMatch_EmitsEmptyContextEnvelope covers the
// "zero relevant memory is a success, not an error" case: stdout is still
// the valid JSON envelope, just with an empty additionalContext.
func TestRunUserPromptSubmit_NoMatch_EmitsEmptyContextEnvelope(t *testing.T) {
	paths := setHookXDGEnv(t)
	startTestDaemon(t, paths) // no seeded memories at all.

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_3","cwd":%q,"prompt":"totally unrelated prompt text"}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunUserPromptSubmit(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunUserPromptSubmit returned error: %v", err)
	}
	assertEmptyContextEnvelope(t, stdout.Bytes(), "UserPromptSubmit")
}

// TestRunUserPromptSubmit_MalformedStdin_DoesNotPanic covers (e) for
// UserPromptSubmit: garbage/empty stdin, or a well-formed-JSON payload
// with an empty prompt, must never panic or return an error.
func TestRunUserPromptSubmit_MalformedStdin_DoesNotPanic(t *testing.T) {
	setHookXDGEnv(t) // no daemon needed: an empty prompt returns before any daemon call.

	cases := []string{
		``,
		`not json at all`,
		`{"prompt": 123}`, // wrong type for prompt
		`null`,
		`{"session_id":"ses_1","cwd":"/tmp","prompt":""}`,
		`{"session_id":"ses_1","cwd":"/tmp","prompt":"   "}`,
	}
	for _, in := range cases {
		var stdout, stderr bytes.Buffer
		err := RunUserPromptSubmit(strings.NewReader(in), &stdout, &stderr)
		if err != nil {
			t.Errorf("RunUserPromptSubmit(%q) returned error: %v", in, err)
		}
		assertEmptyContextEnvelope(t, stdout.Bytes(), "UserPromptSubmit")
	}
}
