package mcp

import (
	"context"
	"strings"
	"testing"

	"mom/internal/memory"
)

// The tests in this file exercise mom_history and mom_supersede
// (mom-5w5.4) against a real, running daemon.Serve instance, the same way
// tools_search_get_test.go/tools_remember_test.go exercise the other
// tools: MCP tool argument parsing -> daemon.TryContext over a real Unix
// socket -> daemon.Dispatch -> real internal/memory.Store, and back.
// startTestDaemon/runOne/firstContentText/nonexistentSocketPath are shared
// helpers defined in tools_search_get_test.go and server_test.go.

// TestMomHistory_RealDaemon_ReturnsFullChain proves mom_history resolves a
// real 3-link supersession chain (built directly via
// internal/memory.Store.Create + Store.Supersede) in order, oldest to
// newest, regardless of which link's id is requested.
func TestMomHistory_RealDaemon_ReturnsFullChain(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D050",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Always create local Selenium driver",
		Summary: "Local driver only.",
	}); err != nil {
		t.Fatalf("seed root memory: %v", err)
	}
	if _, err := store.Supersede(context.Background(), "D050", &memory.Memory{
		ID:      "D051",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Allow RemoteWebDriver",
		Summary: "Remote driver now permitted.",
	}); err != nil {
		t.Fatalf("Supersede D050 -> D051: %v", err)
	}
	if _, err := store.Supersede(context.Background(), "D051", &memory.Memory{
		ID:      "D052",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Resolve driver strategy before construction",
		Summary: "Resolve before constructing any browser.",
	}); err != nil {
		t.Fatalf("Supersede D051 -> D052: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_history","arguments":{"memory_id":"D051"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_history unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "D050 -> D051 -> D052") {
		t.Errorf("mom_history result = %q, want it to include the ordered chain summary", text)
	}
	posD050 := strings.Index(text, "D050")
	posD051 := strings.Index(text, "D051")
	posD052 := strings.Index(text, "D052")
	if !(posD050 < posD051 && posD051 < posD052) {
		t.Errorf("mom_history result = %q, want D050 before D051 before D052", text)
	}
	if !strings.Contains(text, "Allow RemoteWebDriver") {
		t.Errorf("mom_history result = %q, want it to include per-link detail (title)", text)
	}
}

// TestMomHistory_UnknownID_IsCleanToolError proves a nonexistent memory id
// comes back as a structured tool error, not a crash.
func TestMomHistory_UnknownID_IsCleanToolError(t *testing.T) {
	socketPath, _ := startTestDaemon(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_history","arguments":{"memory_id":"D999"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_history with unknown id: isError = %v, want true", result["isError"])
	}
}

// TestMomHistory_MissingMemoryID_IsCleanToolErrorWithoutDaemonCall proves
// required-field validation happens before any daemon call, mirroring
// mom_remember's own missing-field test.
func TestMomHistory_MissingMemoryID_IsCleanToolErrorWithoutDaemonCall(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_history","arguments":{}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_history with no memory_id: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if strings.Contains(text, "unreachable") {
		t.Errorf("mom_history error text = %q, should not mention daemon connectivity for a validation error", text)
	}
}

// TestMomHistory_DaemonUnreachable_IsCleanToolError mirrors
// TestMomSearchAndGet_DaemonUnreachable_StillReturnCleanToolErrors for
// mom_history.
func TestMomHistory_DaemonUnreachable_IsCleanToolError(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_history","arguments":{"memory_id":"D001"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_history with unreachable daemon: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "unreachable") {
		t.Errorf("mom_history error text = %q, want it to mention the daemon being unreachable", text)
	}
}

// TestMomSupersede_RealDaemon_CreatesReplacementAndFlipsOld proves
// mom_supersede's tools/call path creates the replacement memory and
// atomically flips the old one to superseded, verified via
// internal/memory.Store.Get on both ids afterward.
func TestMomSupersede_RealDaemon_CreatesReplacementAndFlipsOld(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D060",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Always create local Selenium driver",
		Summary: "Local driver only.",
	}); err != nil {
		t.Fatalf("seed old memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_supersede","arguments":{"old_id":"D060","type":"decision","title":"Allow RemoteWebDriver","summary":"Remote driver now permitted.","evidence":["test:TestGridConnects"]}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_supersede unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.HasPrefix(text, "Superseded D060 with ") {
		t.Fatalf("mom_supersede result = %q, want it to start with %q", text, "Superseded D060 with ")
	}
	newID := strings.TrimSpace(strings.TrimPrefix(text, "Superseded D060 with "))

	oldMemory, err := store.Get(context.Background(), "D060")
	if err != nil {
		t.Fatalf("store.Get(D060): %v", err)
	}
	if oldMemory.Status != memory.StatusSuperseded {
		t.Errorf("old memory status = %q, want %q", oldMemory.Status, memory.StatusSuperseded)
	}

	newMemory, err := store.Get(context.Background(), newID)
	if err != nil {
		t.Fatalf("store.Get(%q): %v", newID, err)
	}
	if newMemory.Title != "Allow RemoteWebDriver" {
		t.Errorf("new memory title = %q, want %q", newMemory.Title, "Allow RemoteWebDriver")
	}
	if newMemory.Status != memory.StatusActive {
		t.Errorf("new memory status = %q, want default %q", newMemory.Status, memory.StatusActive)
	}
	if !newMemory.SupersedesID.Valid || newMemory.SupersedesID.String != "D060" {
		t.Errorf("new memory SupersedesID = %+v, want D060", newMemory.SupersedesID)
	}
}

// TestMomSupersede_NonActiveOld_IsCleanToolError proves superseding a
// memory that is not currently active (a candidate, here) comes back as a
// clean invalid-request tool error, not a crash, and creates nothing.
func TestMomSupersede_NonActiveOld_IsCleanToolError(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "C020",
		Type:    memory.TypeConstraint,
		Status:  memory.StatusCandidate,
		Title:   "Not yet active",
		Summary: "Still a candidate.",
	}); err != nil {
		t.Fatalf("seed old memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_supersede","arguments":{"old_id":"C020","type":"constraint","title":"Replacement","summary":"Should not be created."}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_supersede on non-active old: isError = %v, want true", result["isError"])
	}

	old, err := store.Get(context.Background(), "C020")
	if err != nil {
		t.Fatalf("store.Get(C020): %v", err)
	}
	if old.Status != memory.StatusCandidate {
		t.Errorf("old memory status = %q, want unchanged %q", old.Status, memory.StatusCandidate)
	}
}

// TestMomSupersede_AlreadySuperseded_IsCleanToolError covers the other
// non-active case: an old memory that is already at the far end of the
// chain (superseded), which must be rejected the same way a
// never-active candidate is.
func TestMomSupersede_AlreadySuperseded_IsCleanToolError(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D070",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Root",
		Summary: "Root summary.",
	}); err != nil {
		t.Fatalf("seed root memory: %v", err)
	}
	if _, err := store.Supersede(context.Background(), "D070", &memory.Memory{
		ID:      "D071",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Replacement",
		Summary: "Replacement summary.",
	}); err != nil {
		t.Fatalf("Supersede D070 -> D071: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_supersede","arguments":{"old_id":"D070","type":"decision","title":"Second replacement","summary":"Should not be created."}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_supersede on already-superseded old: isError = %v, want true", result["isError"])
	}
}

// TestMomSupersede_MissingRequiredField_IsCleanToolErrorWithoutDaemonCall
// proves required-field validation (old_id/type/title/summary) happens
// before any daemon call, mirroring mom_remember's own missing-field test:
// pointing at a nonexistent socket makes any daemon roundtrip fail with an
// "unreachable" error, so getting back a field-validation error instead
// proves validation ran first.
func TestMomSupersede_MissingRequiredField_IsCleanToolErrorWithoutDaemonCall(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_supersede","arguments":{"old_id":"D001","summary":"Missing title and type."}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_supersede with no type/title: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if strings.Contains(text, "unreachable") {
		t.Errorf("mom_supersede error text = %q, should not mention daemon connectivity for a validation error", text)
	}
}

// TestMomSupersede_WorkstreamStateType_IsRejectedByDaemon mirrors
// TestMomRemember_WorkstreamStateType_IsRejectedByDaemon for mom_supersede
// (mom-akp): the replacement's type is rejected once the request reaches
// the daemon, and the old memory is left untouched.
func TestMomSupersede_WorkstreamStateType_IsRejectedByDaemon(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D080",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Root",
		Summary: "Root summary.",
	}); err != nil {
		t.Fatalf("seed old memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_supersede","arguments":{"old_id":"D080","type":"workstream-state","title":"Should not be created","summary":"Rejected at the daemon."}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_supersede type=workstream-state: isError = %v, want true", result["isError"])
	}

	old, err := store.Get(context.Background(), "D080")
	if err != nil {
		t.Fatalf("store.Get(D080): %v", err)
	}
	if old.Status != memory.StatusActive {
		t.Errorf("old memory status = %q, want unchanged %q", old.Status, memory.StatusActive)
	}
}

// TestMomSupersede_DaemonUnreachable_IsCleanToolError mirrors
// TestMomRemember_DaemonUnreachable_IsCleanToolError for mom_supersede.
func TestMomSupersede_DaemonUnreachable_IsCleanToolError(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_supersede","arguments":{"old_id":"D001","type":"decision","title":"Allow RemoteWebDriver","summary":"Remote driver now permitted."}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_supersede with unreachable daemon: isError = %v, want true", result["isError"])
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "unreachable") {
		t.Errorf("mom_supersede error text = %q, want it to mention the daemon being unreachable", text)
	}
}
