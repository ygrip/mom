package mcp

import (
	"context"
	"strings"
	"testing"

	"mom/internal/memory"
)

// The tests in this file exercise mom_remember (mom-5w5.3) against a real,
// running daemon.Serve instance, the same way tools_search_get_test.go
// exercises mom_search/mom_get: MCP tool argument parsing ->
// daemon.TryContext over a real Unix socket -> daemon.Dispatch -> real
// internal/memory.Store, and back. startTestDaemon/runOne/firstContentText/
// nonexistentSocketPath are shared helpers defined in
// tools_search_get_test.go and server_test.go.

// TestMomRemember_RealDaemon_CreatesVerifiedByDefault proves a
// mom_remember call with only the required fields creates a real memory
// row that is immediately eligible for automatic retrieval.
//
// This is deliberately not the daemon's own default (dispatchRemember
// still creates candidates, which is what extraction-born drafts need).
// The MCP handler overrides it because reaching that handler means an
// agent explicitly chose to record something — the "explicit agent
// decision" promotion path — and a candidate scores 0 in ranking, so defaulting to
// candidate here means every memory an agent records is invisible to the
// automatic context that is supposed to surface it.
func TestMomRemember_RealDaemon_CreatesVerifiedByDefault(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_remember","arguments":{"type":"decision","title":"Use RemoteDriver","summary":"Select RemoteDriver before browser creation.","evidence":["test:TestGridConnects"]}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_remember unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "status: verified") {
		t.Errorf("mom_remember result = %q, want it to report status: verified", text)
	}

	id := extractMemoryID(t, text)
	store := memory.NewStore(sqlDB)
	m, err := store.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("store.Get(%q): %v", id, err)
	}
	if m.Status != memory.StatusVerified {
		t.Errorf("created memory status = %q, want %q", m.Status, memory.StatusVerified)
	}
	if m.Title != "Use RemoteDriver" {
		t.Errorf("created memory title = %q, want %q", m.Title, "Use RemoteDriver")
	}
	if len(m.Evidence) != 1 || m.Evidence[0] != "test:TestGridConnects" {
		t.Errorf("created memory evidence = %v, want [test:TestGridConnects]", m.Evidence)
	}
}

// TestMomRemember_ExplicitVerifiedStatus_CreatesVerifiedMemory proves the
// "explicit agent decision" promotion path end-to-end: an explicit
// status:"verified" input reaches dispatchRemember via the new
// daemon.RememberRequest.Status field and lands as a verified memory, not
// just a candidate.
func TestMomRemember_ExplicitVerifiedStatus_CreatesVerifiedMemory(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_remember","arguments":{"type":"constraint","title":"RemoteDriver required","summary":"Never create a local WebDriver in CI.","status":"verified"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_remember unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "status: verified") {
		t.Errorf("mom_remember result = %q, want it to report status: verified", text)
	}

	id := extractMemoryID(t, text)
	store := memory.NewStore(sqlDB)
	m, err := store.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("store.Get(%q): %v", id, err)
	}
	if m.Status != memory.StatusVerified {
		t.Errorf("created memory status = %q, want %q", m.Status, memory.StatusVerified)
	}
}

// TestMomRemember_MissingRequiredField_IsCleanToolErrorWithoutDaemonCall
// proves required-field validation (type/title/summary) happens before any
// daemon call: pointing at a socket path that does not exist would make
// *any* daemon roundtrip fail with an "unreachable" error, so getting back
// an error about the missing field instead proves validation ran first.
func TestMomRemember_MissingRequiredField_IsCleanToolErrorWithoutDaemonCall(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_remember","arguments":{"type":"decision","summary":"Select RemoteDriver before browser creation."}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_remember with no title: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "title") {
		t.Errorf("mom_remember error text = %q, want it to mention the missing %q field", text, "title")
	}
	if strings.Contains(text, "unreachable") {
		t.Errorf("mom_remember error text = %q, should not mention daemon connectivity for a missing-field error", text)
	}
}

// TestMomRemember_InvalidStatus_IsCleanToolErrorWithoutDaemonCall proves an
// out-of-range status value (anything other than "candidate"/"verified") is
// rejected the same way a missing required field is: before any daemon
// call, using the same nonexistent-socket technique as the missing-field
// test above to distinguish a validation error from a connectivity error.
func TestMomRemember_InvalidStatus_IsCleanToolErrorWithoutDaemonCall(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_remember","arguments":{"type":"decision","title":"x","summary":"y","status":"active"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_remember with status=active: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "status") {
		t.Errorf("mom_remember error text = %q, want it to mention the invalid status", text)
	}
	if strings.Contains(text, "unreachable") {
		t.Errorf("mom_remember error text = %q, should not mention daemon connectivity for a validation error", text)
	}
}

// TestMomRemember_DaemonUnreachable_IsCleanToolError proves otherwise-valid
// input against an unreachable daemon comes back as a structured tool
// error (isError:true), not a crash — mirroring
// TestMomSearchAndGet_DaemonUnreachable_StillReturnCleanToolErrors.
func TestMomRemember_DaemonUnreachable_IsCleanToolError(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_remember","arguments":{"type":"decision","title":"Use RemoteDriver","summary":"Select RemoteDriver before browser creation."}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_remember with unreachable daemon: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "unreachable") {
		t.Errorf("mom_remember error text = %q, want it to mention the daemon being unreachable", text)
	}
}

// TestMomRemember_WorkstreamStateType_IsRejectedByDaemon proves that,
// although handleRemember itself only checks "type" is non-empty (its enum
// is enforced by the JSON schema / at the daemon, not here), a request to
// create a workstream-state memory is rejected once it reaches the daemon
// (mom-akp): workstream-state remains a recognized MemoryType so existing
// rows keep working, but it is no longer creatable via mom_remember, since
// mom_workstream_set is the intended writer for that kind of data.
func TestMomRemember_WorkstreamStateType_IsRejectedByDaemon(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_remember","arguments":{"type":"workstream-state","title":"Should not be created","summary":"Rejected at the daemon."}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_remember type=workstream-state: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "workstream-state") {
		t.Errorf("mom_remember error text = %q, want it to mention the rejected type", text)
	}

	store := memory.NewStore(sqlDB)
	results, err := store.List(context.Background(), memory.Filter{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(results) != 0 {
		t.Errorf("List after rejected mom_remember = %v, want no rows created", results)
	}
}

// extractMemoryID pulls the memory id out of handleRemember's "Remembered
// as <id> (status: ...)" confirmation text.
func extractMemoryID(t *testing.T, text string) string {
	t.Helper()
	const prefix = "Remembered as "
	if !strings.HasPrefix(text, prefix) {
		t.Fatalf("confirmation text = %q, want it to start with %q", text, prefix)
	}
	rest := strings.TrimPrefix(text, prefix)
	id, _, ok := strings.Cut(rest, " ")
	if !ok {
		t.Fatalf("confirmation text = %q, could not extract memory id", text)
	}
	return id
}
