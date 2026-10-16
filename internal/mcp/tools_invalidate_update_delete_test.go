package mcp

import (
	"context"
	"strings"
	"testing"

	"mom/internal/memory"
)

// The tests in this file exercise mom_invalidate, mom_update, and
// mom_delete against a real, running daemon.Serve instance, the same way
// tools_history_supersede_test.go exercises mom_history/mom_supersede:
// MCP tool argument parsing -> daemon.TryContext over a real Unix socket
// -> daemon.Dispatch -> real internal/memory.Store, and back.

// TestMomInvalidate_RealDaemon_TransitionsAndRecordsReason proves
// mom_invalidate transitions a real memory to invalidated and records the
// given reason as evidence.
func TestMomInvalidate_RealDaemon_TransitionsAndRecordsReason(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D800",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Wrong decision",
		Summary: "Turned out to be wrong.",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_invalidate","arguments":{"memory_id":"D800","reason":"proven wrong by later testing"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_invalidate unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "Invalidated D800") {
		t.Errorf("mom_invalidate result = %q, want it to mention Invalidated D800", text)
	}

	got, err := store.Get(context.Background(), "D800")
	if err != nil {
		t.Fatalf("store.Get(D800): %v", err)
	}
	if got.Status != memory.StatusInvalidated {
		t.Errorf("status = %q, want %q", got.Status, memory.StatusInvalidated)
	}
	found := false
	for _, e := range got.Evidence {
		if e == "proven wrong by later testing" {
			found = true
		}
	}
	if !found {
		t.Errorf("Evidence = %v, want the invalidation reason recorded", got.Evidence)
	}
}

// TestMomInvalidate_MissingMemoryID_IsCleanToolErrorWithoutDaemonCall
// mirrors mom_history's own missing-field test.
func TestMomInvalidate_MissingMemoryID_IsCleanToolErrorWithoutDaemonCall(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_invalidate","arguments":{}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_invalidate with no memory_id: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if strings.Contains(text, "unreachable") {
		t.Errorf("mom_invalidate error text = %q, should not mention daemon connectivity for a validation error", text)
	}
}

// TestMomInvalidate_IllegalTransition_IsCleanToolError proves an illegal
// lifecycle transition (invalidating an already-superseded memory) comes
// back as a clean tool error, not a crash, and leaves the row untouched.
func TestMomInvalidate_IllegalTransition_IsCleanToolError(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D801",
		Type:    memory.TypeDecision,
		Status:  memory.StatusSuperseded,
		Title:   "Already superseded",
		Summary: "Terminal status.",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_invalidate","arguments":{"memory_id":"D801"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_invalidate on a superseded memory: isError = %v, want true", result["isError"])
	}

	got, err := store.Get(context.Background(), "D801")
	if err != nil {
		t.Fatalf("store.Get(D801): %v", err)
	}
	if got.Status != memory.StatusSuperseded {
		t.Errorf("status changed despite illegal transition: got %q, want %q", got.Status, memory.StatusSuperseded)
	}
}

// TestMomUpdate_RealDaemon_ChangesOnlyGivenFields proves mom_update changes
// only the fields supplied, leaving status and other fields untouched.
func TestMomUpdate_RealDaemon_ChangesOnlyGivenFields(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D810",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Old title",
		Summary: "Old summary",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_update","arguments":{"memory_id":"D810","summary":"Corrected summary"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_update unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "Updated D810") {
		t.Errorf("mom_update result = %q, want it to mention Updated D810", text)
	}

	got, err := store.Get(context.Background(), "D810")
	if err != nil {
		t.Fatalf("store.Get(D810): %v", err)
	}
	if got.Summary != "Corrected summary" {
		t.Errorf("Summary = %q, want %q", got.Summary, "Corrected summary")
	}
	if got.Title != "Old title" {
		t.Errorf("Title = %q, want unchanged %q", got.Title, "Old title")
	}
	if got.Status != memory.StatusActive {
		t.Errorf("Status = %q, want unchanged %q", got.Status, memory.StatusActive)
	}
}

// TestMomUpdate_NoFieldsToChange_IsCleanToolError proves an update call
// with only memory_id (no correction fields) is rejected before any daemon
// call.
func TestMomUpdate_NoFieldsToChange_IsCleanToolError(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_update","arguments":{"memory_id":"D001"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_update with no fields to change: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if strings.Contains(text, "unreachable") {
		t.Errorf("mom_update error text = %q, should not mention daemon connectivity for a validation error", text)
	}
}

// TestMomDelete_RealDaemon_RemovesMemory proves mom_delete permanently
// removes the memory when confirm is true.
func TestMomDelete_RealDaemon_RemovesMemory(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D820",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Mistake",
		Summary: "Should never have been created.",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_delete","arguments":{"memory_id":"D820","confirm":true}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_delete unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "Deleted D820") {
		t.Errorf("mom_delete result = %q, want it to mention Deleted D820", text)
	}

	if _, err := store.Get(context.Background(), "D820"); err == nil {
		t.Fatal("store.Get(D820) after mom_delete: want an error (not found), got nil")
	}
}

// TestMomDelete_WithoutConfirm_IsCleanToolErrorWithoutDaemonCall proves
// mom_delete refuses to delete when confirm is missing/false, and never
// even reaches the daemon.
func TestMomDelete_WithoutConfirm_IsCleanToolErrorWithoutDaemonCall(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_delete","arguments":{"memory_id":"D001"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_delete without confirm: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if strings.Contains(text, "unreachable") {
		t.Errorf("mom_delete error text = %q, should not mention daemon connectivity for a validation error", text)
	}
}
