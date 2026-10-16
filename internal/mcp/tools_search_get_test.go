package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mom/internal/config"
	"mom/internal/daemon"
	"mom/internal/db"
	"mom/internal/memory"
)

// The tests in this file exercise mom_search and mom_get (mom-5w5.2)
// against a real, running daemon.Serve instance — not just Dispatch
// directly — so they prove the whole path: MCP tool argument parsing ->
// daemon.TryContext over a real Unix socket -> daemon.Dispatch -> real
// internal/memory.Store, and back.

// shortSocketDir mirrors internal/daemon/server_test.go's helper of the
// same name: AF_UNIX socket paths are capped well under what a
// t.TempDir()-derived path (which embeds the full test name) can exceed.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mom-mcp-sock-")
	if err != nil {
		t.Fatalf("create socket temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// newMigratedDB opens and migrates a fresh sqlite database under
// t.TempDir(), mirroring internal/daemon's own test helper.
func newMigratedDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", path, err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Migrate(sqlDB, path); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	return sqlDB
}

// waitForSocket polls until a Unix socket exists (and accepts a dial) at
// path, or fails the test after a short deadline.
func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("unix", path, 50*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("socket %s never became dialable", path)
}

// startTestDaemon starts a real daemon.Serve against a fresh migrated db
// and socket, returning the socket path. The daemon is stopped and its
// goroutine's exit is awaited via t.Cleanup.
func startTestDaemon(t *testing.T) (socketPath string, sqlDB *sql.DB) {
	t.Helper()

	sqlDB = newMigratedDB(t)
	cfg := config.DefaultConfig()
	cfg.Context.MinimumScore = 0
	cfg.Context.MaxMemories = 10
	cfg.Context.TargetTokens = 1000
	cfg.Context.MaxTokens = 2000

	socketPath = filepath.Join(shortSocketDir(t), "mom.sock")

	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() { serveErr <- daemon.Serve(ctx, socketPath, sqlDB, &cfg) }()

	t.Cleanup(func() {
		cancel()
		select {
		case <-serveErr:
		case <-time.After(5 * time.Second):
			t.Fatal("daemon.Serve did not return within 5s of shutdown")
		}
	})

	waitForSocket(t, socketPath)
	return socketPath, sqlDB
}

// runOne feeds a single JSON-RPC line to a fresh Server against socketPath
// and returns its decoded "result" object.
func runOne(t *testing.T, socketPath, line string) map[string]any {
	t.Helper()
	in := strings.NewReader(line + "\n")
	var out bytes.Buffer

	srv := NewServer(in, &out, socketPath)
	if err := srv.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	resp := decodeLines(t, out.Bytes())["1"]
	if resp == nil {
		t.Fatalf("no response for id 1, got: %s", out.String())
	}
	if resp["error"] != nil {
		t.Fatalf("unexpected JSON-RPC error: %v", resp["error"])
	}
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("result is not an object: %v", resp["result"])
	}
	return result
}

func firstContentText(t *testing.T, result map[string]any) string {
	t.Helper()
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("content missing/empty: %v", result)
	}
	block, ok := content[0].(map[string]any)
	if !ok {
		t.Fatalf("content[0] is not an object: %v", content[0])
	}
	text, _ := block["text"].(string)
	return text
}

// TestMomSearch_RealDaemon_ReturnsMatchingResults proves mom_search's
// tools/call path reaches a real daemon and formats its Results as
// "<id>  <score>  <title>" lines, matching `mom search`'s own style.
func TestMomSearch_RealDaemon_ReturnsMatchingResults(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D020",
		Type:    memory.TypeDecision,
		Status:  memory.StatusVerified,
		Title:   "flywheel flywheel",
		Summary: "flywheel flywheel summary",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{"query":"flywheel"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_search unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "D020") {
		t.Errorf("mom_search result = %q, want it to mention D020", text)
	}
	if !strings.Contains(text, "flywheel flywheel") {
		t.Errorf("mom_search result = %q, want it to mention the memory's title", text)
	}
}

// TestMomSearch_StatusFilter proves mom-5w5.6's status breadth filter
// reaches the daemon end to end through the real MCP tool argument path:
// an unset/"latest" status only surfaces the verified memory, while
// "candidate"/"superseded"/"all" reach the ones automatic retrieval
// (and mom_search's old, always-eligible-only behavior) would hide.
func TestMomSearch_StatusFilter(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	seed := func(id string, status memory.Status) {
		t.Helper()
		if err := store.Create(context.Background(), &memory.Memory{
			ID:      id,
			Type:    memory.TypeDecision,
			Status:  status,
			Title:   "crankshaft crankshaft",
			Summary: "crankshaft crankshaft summary",
		}); err != nil {
			t.Fatalf("seed memory %q: %v", id, err)
		}
	}
	seed("D030", memory.StatusVerified)
	seed("D031", memory.StatusCandidate)
	seed("D032", memory.StatusSuperseded)

	search := func(status string) string {
		t.Helper()
		args := `"query":"crankshaft"`
		if status != "" {
			args += `,"status":"` + status + `"`
		}
		line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{` + args + `}}}`
		result := runOne(t, socketPath, line)
		if isErr, _ := result["isError"].(bool); isErr {
			t.Fatalf("mom_search status=%q unexpectedly errored: %s", status, firstContentText(t, result))
		}
		return firstContentText(t, result)
	}

	if got := search(""); !strings.Contains(got, "D030") || strings.Contains(got, "D031") || strings.Contains(got, "D032") {
		t.Errorf("mom_search (unset/latest): want only D030, got:\n%s", got)
	}
	if got := search("candidate"); !strings.Contains(got, "D031") || strings.Contains(got, "D030") || strings.Contains(got, "D032") {
		t.Errorf("mom_search status=candidate: want only D031, got:\n%s", got)
	}
	if got := search("superseded"); !strings.Contains(got, "D032") || strings.Contains(got, "D030") || strings.Contains(got, "D031") {
		t.Errorf("mom_search status=superseded: want only D032, got:\n%s", got)
	}
	if got := search("all"); !strings.Contains(got, "D030") || !strings.Contains(got, "D031") || !strings.Contains(got, "D032") {
		t.Errorf("mom_search status=all: want D030, D031, and D032 all present, got:\n%s", got)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{"query":"crankshaft","status":"not-a-real-filter"}}}`
	result := runOne(t, socketPath, line)
	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_search status=not-a-real-filter: isError = %v, want true", result["isError"])
	}
}

// TestMomSearch_TypeFilter_WorkstreamState_PreExistingRow_StillReturned is
// the MCP-level read-path regression guard for mom-akp: it seeds a
// workstream-state memory directly via a raw SQL insert -- bypassing
// Store.Create's now-stricter write-path Creatable() gate, the same way a
// row written before this change (or by any other path) would already
// exist -- and asserts mom_search's type filter and mom_get still surface
// it untouched. workstream-state was made non-creatable via
// mom_remember/mom_supersede, but it must remain fully readable/filterable.
func TestMomSearch_TypeFilter_WorkstreamState_PreExistingRow_StillReturned(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	if _, err := sqlDB.Exec(
		`INSERT INTO memories (id, type, status, title, summary) VALUES (?, ?, ?, ?, ?)`,
		"W901", "workstream-state", "verified",
		"gyroscope gyroscope", "gyroscope gyroscope summary",
	); err != nil {
		t.Fatalf("seed pre-existing workstream-state row: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{"query":"gyroscope","type":"workstream-state"}}}`
	result := runOne(t, socketPath, line)
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_search type=workstream-state unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "W901") {
		t.Errorf("mom_search type=workstream-state result = %q, want it to include the pre-existing row W901", text)
	}

	get := runOne(t, socketPath, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_get","arguments":{"memory_id":"W901"}}}`)
	if isErr, _ := get["isError"].(bool); isErr {
		t.Fatalf("mom_get W901 unexpectedly errored: %s", firstContentText(t, get))
	}
	getText := firstContentText(t, get)
	if !strings.Contains(getText, "Type: workstream-state") {
		t.Errorf("mom_get W901 result = %q, want it to show Type: workstream-state", getText)
	}
}

// TestMomSearch_LimitOverridesDefault proves mom-pyg end to end through the
// real MCP tool argument path: mom_search's "limit" argument actually
// changes how many results come back, not just the daemon's SQL
// candidate-fetch cap while the response silently stayed pinned to
// startTestDaemon's configured default (MaxMemories=10).
func TestMomSearch_LimitOverridesDefault(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	const total = 15
	ids := make([]string, total)
	for i := 0; i < total; i++ {
		id := "D060" + string(rune('a'+i))
		ids[i] = id
		if err := store.Create(context.Background(), &memory.Memory{
			ID:      id,
			Type:    memory.TypeDecision,
			Status:  memory.StatusVerified,
			Title:   "distributor distributor",
			Summary: "distributor distributor summary",
		}); err != nil {
			t.Fatalf("seed memory %q: %v", id, err)
		}
	}

	search := func(args string) string {
		t.Helper()
		line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{` + args + `}}}`
		result := runOne(t, socketPath, line)
		if isErr, _ := result["isError"].(bool); isErr {
			t.Fatalf("mom_search(%s) unexpectedly errored: %s", args, firstContentText(t, result))
		}
		return firstContentText(t, result)
	}
	countMatches := func(text string) int {
		n := 0
		for _, id := range ids {
			if strings.Contains(text, id) {
				n++
			}
		}
		return n
	}

	withLimit := search(`"query":"distributor","limit":15`)
	if got := countMatches(withLimit); got != total {
		t.Errorf("mom_search limit=15: want all %d seeded ids present, got %d in:\n%s", total, got, withLimit)
	}

	withoutLimit := search(`"query":"distributor"`)
	if got := countMatches(withoutLimit); got != 10 {
		t.Errorf("mom_search (no limit): want the default-capped count (10) of ids present, got %d in:\n%s", got, withoutLimit)
	}
}

// TestMomSearch_SuggestsProjectOnTypo proves mom_search's zero-results
// message suggests the closest real project key when the "project"
// argument is a likely typo of one, end to end through the real daemon.
func TestMomSearch_SuggestsProjectOnTypo(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:        "D033",
		Type:      memory.TypeDecision,
		Status:    memory.StatusVerified,
		ProjectID: sql.NullString{String: "github.com/acme/punakawan", Valid: true},
		Title:     "camshaft camshaft",
		Summary:   "camshaft camshaft summary",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{"query":"camshaft","project":"punokawan"}}}`
	result := runOne(t, socketPath, line)
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_search unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "did you mean") || !strings.Contains(text, "github.com/acme/punakawan") {
		t.Errorf("mom_search project=punokawan: want a \"did you mean github.com/acme/punakawan\" hint, got: %s", text)
	}
}

// TestMomSearch_MissingQuery_IsCleanToolError proves an empty/missing
// query is rejected as a tool error, not sent to the daemon at all.
func TestMomSearch_MissingQuery_IsCleanToolError(t *testing.T) {
	socketPath, _ := startTestDaemon(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_search with no query: isError = %v, want true", result["isError"])
	}
}

// TestMomGet_RealDaemon_ReturnsFullBodyAndEvidence proves mom_get's
// tools/call path returns the complete memory — specifically its body and
// evidence, the detail §15 Progressive Retrieval says automatic
// retrieval/render deliberately hides. Render never includes a memory's
// body (see internal/retrieval/render.go), so finding the body text in
// mom_get's output — and not merely the summary — is the load-bearing
// assertion of this test.
func TestMomGet_RealDaemon_ReturnsFullBodyAndEvidence(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)

	const bodyText = "This is the full rationale, never shown by automatic context rendering."
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:       "D021",
		Type:     memory.TypeDecision,
		Status:   memory.StatusActive,
		Title:    "Use RemoteDriver",
		Summary:  "Select RemoteDriver before browser creation.",
		Body:     sql.NullString{String: bodyText, Valid: true},
		Evidence: []string{"test:TestGridConnects"},
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_get","arguments":{"memory_id":"D021"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("mom_get unexpectedly errored: %s", firstContentText(t, result))
	}
	text := firstContentText(t, result)
	if !strings.Contains(text, "D021") {
		t.Errorf("mom_get result = %q, want it to mention D021", text)
	}
	if !strings.Contains(text, bodyText) {
		t.Errorf("mom_get result missing body text: %q", text)
	}
	if !strings.Contains(text, "test:TestGridConnects") {
		t.Errorf("mom_get result missing evidence: %q", text)
	}
}

// TestMomGet_UnknownID_IsCleanToolError proves a nonexistent memory id
// comes back as a structured tool error (the daemon's not_found
// ProtocolError, surfaced through the tool), not a crash.
func TestMomGet_UnknownID_IsCleanToolError(t *testing.T) {
	socketPath, _ := startTestDaemon(t)

	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_get","arguments":{"memory_id":"D999"}}}`
	result := runOne(t, socketPath, line)

	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("mom_get with unknown id: isError = %v, want true", result["isError"])
	}
}

// TestMomSearchAndGet_DaemonUnreachable_StillReturnCleanToolErrors
// reconfirms, after wiring real handler logic, that mom-5w5.1's
// unreachable-daemon acceptance criterion still holds for these two tools
// specifically (TestToolsCallDaemonUnreachableReturnsToolErrorAndSurvives
// in server_test.go already covers mom_search/mom_handoff generically;
// this adds mom_get and a non-empty-query mom_search).
func TestMomSearchAndGet_DaemonUnreachable_StillReturnCleanToolErrors(t *testing.T) {
	socketPath := nonexistentSocketPath(t)

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{"query":"anything"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"mom_get","arguments":{"memory_id":"D001"}}}`,
	}, "\n") + "\n"

	in := strings.NewReader(input)
	var out bytes.Buffer
	srv := NewServer(in, &out, socketPath)
	if err := srv.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	responses := decodeLines(t, out.Bytes())
	for _, id := range []string{"1", "2"} {
		resp := responses[id]
		if resp == nil {
			t.Fatalf("no response for id %s", id)
		}
		result, ok := resp["result"].(map[string]any)
		if !ok {
			t.Fatalf("id %s: result is not an object: %v", id, resp["result"])
		}
		if isErr, _ := result["isError"].(bool); !isErr {
			t.Fatalf("id %s: isError = %v, want true (daemon unreachable)", id, result["isError"])
		}
		text := firstContentText(t, result)
		if !strings.Contains(text, "unreachable") {
			t.Errorf("id %s: tool error text = %q, want it to mention the daemon being unreachable", id, text)
		}
	}
}
