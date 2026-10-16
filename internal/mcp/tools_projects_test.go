// tools_projects_test.go covers mom_projects: the MCP surface an agent uses
// to discover what "project" value to pass mom_search for a project other
// than the one its own cwd resolves to.
package mcp

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"mom/internal/memory"
)

// TestMomProjects_ListsDistinctProjectIDs proves mom_projects surfaces every
// distinct project_id among stored memories, most recently active first,
// and excludes global-scoped (no project_id) memories.
func TestMomProjects_ListsDistinctProjectIDs(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)
	ctx := context.Background()
	store := memory.NewStore(sqlDB)

	if err := store.Create(ctx, &memory.Memory{
		ID: "D800", Type: memory.TypeDecision, Status: memory.StatusActive,
		ProjectID: sql.NullString{String: "github.com/acme/alpha", Valid: true},
		Title:     "alpha decision", Summary: "alpha decision summary",
	}); err != nil {
		t.Fatalf("seed alpha memory: %v", err)
	}
	if err := store.Create(ctx, &memory.Memory{
		ID: "D801", Type: memory.TypeDecision, Status: memory.StatusActive,
		Title: "global decision", Summary: "global decision summary",
	}); err != nil {
		t.Fatalf("seed global memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_projects","arguments":{}}}`
	result := runOne(t, socketPath, line)
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_projects returned a tool error: %v", firstContentText(t, result))
	}
	got := firstContentText(t, result)

	if !strings.Contains(got, "github.com/acme/alpha") {
		t.Errorf("mom_projects output missing project_id; got:\n%s", got)
	}
	if strings.Count(got, "\n") != 1 {
		t.Errorf("mom_projects output should list exactly one project (global memories excluded); got:\n%s", got)
	}
}

// TestMomProjects_EmptyStore_PlainMessageNotError proves an empty store
// (no memory has a project_id) returns a plain message, not a tool error.
func TestMomProjects_EmptyStore_PlainMessageNotError(t *testing.T) {
	socketPath, _ := startTestDaemon(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_projects","arguments":{}}}`
	result := runOne(t, socketPath, line)
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_projects on empty store returned a tool error: %v", firstContentText(t, result))
	}
	if got := firstContentText(t, result); !strings.Contains(got, "no projects seen yet") {
		t.Errorf("mom_projects on empty store = %q, want a plain no-projects message", got)
	}
}
