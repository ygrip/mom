package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"mom/internal/memory"
)

func TestMomKnows_RealDaemonPaginationFiltersAndErrors(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)
	const projectID = "github.com/ygrip/mom"
	store := memory.NewStore(sqlDB)
	for i, status := range []memory.Status{memory.StatusCandidate, memory.StatusVerified, memory.StatusActive, memory.StatusSuperseded, memory.StatusDeprecated, memory.StatusInvalidated} {
		if err := store.Create(context.Background(), &memory.Memory{
			ID: fmt.Sprintf("M%d", i+1), Type: memory.TypeLearning, Status: status,
			ProjectID: sql.NullString{String: projectID, Valid: true}, Title: fmt.Sprintf("Title %d", i+1), Summary: "summary",
		}); err != nil {
			t.Fatalf("Create(M%d): %v", i+1, err)
		}
	}
	first := runOne(t, socketPath, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_knows","arguments":{"project":"github.com/ygrip/mom"}}}`)
	if first["isError"] == true {
		t.Fatalf("mom_knows error = %v", first)
	}
	text := firstContentText(t, first)
	if strings.Count(text, "[") != 5 || !strings.Contains(text, "M6  Title 6  [invalidated]") {
		t.Fatalf("mom_knows first = %q", text)
	}
	next := mcpTokenLine(t, text, "next_page: ")
	second := runOne(t, socketPath, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_knows","arguments":{"page_token":"%s"}}}`, next))
	secondText := firstContentText(t, second)
	if strings.Count(secondText, "[") != 1 || !strings.Contains(secondText, "previous_page: ") {
		t.Fatalf("mom_knows second = %q", secondText)
	}
	candidate := runOne(t, socketPath, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_knows","arguments":{"project":"github.com/ygrip/mom","status":"candidate"}}}`)
	if text := firstContentText(t, candidate); text != "M1  Title 1  [candidate]" {
		t.Fatalf("mom_knows candidate = %q", text)
	}
	empty := runOne(t, socketPath, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_knows","arguments":{"project":"github.com/ygrip/empty"}}}`)
	if text := firstContentText(t, empty); text != "mom_knows: no memories found" {
		t.Fatalf("mom_knows empty = %q", text)
	}
	invalid := runOne(t, socketPath, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_knows","arguments":{"page_token":"%%%"}}}`)
	if invalid["isError"] != true {
		t.Fatalf("mom_knows invalid token = %v", invalid)
	}
}

func TestMomKnows_UnreachableDaemonIsToolError(t *testing.T) {
	srv := NewServer(strings.NewReader(""), &bytes.Buffer{}, nonexistentSocketPath(t))
	result := handleKnows(context.Background(), srv, nil)
	if !result.IsError || !strings.Contains(result.Content[0].Text, "unreachable") {
		t.Fatalf("handleKnows unreachable = %+v", result)
	}
}

func mcpTokenLine(t *testing.T, output, prefix string) string {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimPrefix(line, prefix)
		}
	}
	t.Fatalf("missing %q in %q", prefix, output)
	return ""
}
