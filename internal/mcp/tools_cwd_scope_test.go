package mcp

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mom/internal/config"
	"mom/internal/daemon"
)

// runGitMCP runs a git command against dir, mirroring cmd/mom/cli_test.go's
// runGit helper (a separate test binary, so it can't be reused directly).
func runGitMCP(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// TestMomRemember_ThenMomSearch_DefaultFilter_FindsIt is the mom-q6m
// regression test: handleRemember/handleSearch now send the mom MCP
// server process's own working directory as daemon.Request.CWD, so a
// mom_remember call with no explicit project_id gets scoped to the real
// project detectScope resolves from that cwd, rather than the Global tier
// (scoreGlobal=0.4 in internal/retrieval/scope.go) empty-cwd used to force
// it into. Unlike startTestDaemon's shared helper (MinimumScore=0, chosen
// so other tests aren't coupled to the composite-score formula), this test
// runs against config.DefaultConfig()'s real MinimumScore (0.55): before
// mom-q6m's fix, a Global-scoped, default-confidence/importance memory
// could never exceed 0.4*1.0*0.85=0.34, always below 0.55, regardless of
// how exact the match was -- reproducing the live "mom_remember then
// mom_search finds nothing" failure this bug was filed from.
func TestMomRemember_ThenMomSearch_DefaultFilter_FindsIt(t *testing.T) {
	sqlDB := newMigratedDB(t)
	cfg := config.DefaultConfig()

	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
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

	rememberLine := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_remember","arguments":{` +
		`"type":"learning","title":"mom-q6m round trip proof","summary":"mom-q6m round trip proof summary",` +
		`"status":"verified"}}}`
	rememberResult := runOne(t, socketPath, rememberLine)
	if isErr, _ := rememberResult["isError"].(bool); isErr {
		t.Fatalf("mom_remember unexpectedly errored: %s", firstContentText(t, rememberResult))
	}

	searchLine := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{"query":"mom-q6m round trip proof"}}}`
	searchResult := runOne(t, socketPath, searchLine)
	if isErr, _ := searchResult["isError"].(bool); isErr {
		t.Fatalf("mom_search unexpectedly errored: %s", firstContentText(t, searchResult))
	}
	text := firstContentText(t, searchResult)
	if !strings.Contains(text, "mom-q6m round trip proof") {
		t.Fatalf("mom_search (default status=latest) after mom_remember with no project_id = %q, "+
			"want it to find the memory it just created", text)
	}
}

// TestMomTools_DirArg_OverridesProcessCWD proves the "dir" tool argument on
// mom_search, mom_knows, mom_remember, and mom_workstream_set makes project
// detection run against the named directory instead of the MCP server
// process's own cwd (processCWD) -- the fix for a long-lived server started
// in one repo but asked about another (the bug this whole file documents).
func TestMomTools_DirArg_OverridesProcessCWD(t *testing.T) {
	socketPath, _ := startTestDaemon(t)

	otherRepo := t.TempDir()
	runGitMCP(t, otherRepo, "init")
	runGitMCP(t, otherRepo, "remote", "add", "origin", "https://github.com/acme/mcp-dir-test.git")
	const otherProject = "github.com/acme/mcp-dir-test"

	// mom_remember with an explicit "dir" scopes the new memory to that
	// directory's project, not the server process's own cwd.
	rememberLine := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_remember","arguments":{` +
		`"type":"learning","title":"dir arg proof","summary":"dir arg proof summary","status":"verified",` +
		`"dir":"` + otherRepo + `"}}}`
	rememberResult := runOne(t, socketPath, rememberLine)
	if isErr, _ := rememberResult["isError"].(bool); isErr {
		t.Fatalf("mom_remember with dir unexpectedly errored: %s", firstContentText(t, rememberResult))
	}

	// mom_search without "dir" (falls back to processCWD, a different
	// project) must not find it.
	plainSearch := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{"query":"dir arg proof"}}}`
	plainResult := runOne(t, socketPath, plainSearch)
	if text := firstContentText(t, plainResult); strings.Contains(text, "dir arg proof") {
		t.Fatalf("mom_search (no dir): result = %q, must not find a memory scoped to a different directory's project", text)
	}

	// mom_search with "dir" pointing at the same directory finds it.
	dirSearch := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{"query":"dir arg proof","dir":"` + otherRepo + `"}}}`
	dirResult := runOne(t, socketPath, dirSearch)
	if isErr, _ := dirResult["isError"].(bool); isErr {
		t.Fatalf("mom_search with dir unexpectedly errored: %s", firstContentText(t, dirResult))
	}
	if text := firstContentText(t, dirResult); !strings.Contains(text, "dir arg proof") {
		t.Fatalf("mom_search with dir=%s: result = %q, want it to find the memory", otherRepo, text)
	}

	// mom_knows with "dir" surfaces the same memory via browse.
	knowsLine := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_knows","arguments":{"dir":"` + otherRepo + `"}}}`
	knowsResult := runOne(t, socketPath, knowsLine)
	if isErr, _ := knowsResult["isError"].(bool); isErr {
		t.Fatalf("mom_knows with dir unexpectedly errored: %s", firstContentText(t, knowsResult))
	}
	if text := firstContentText(t, knowsResult); !strings.Contains(text, "dir arg proof") {
		t.Fatalf("mom_knows with dir=%s: result = %q, want it to list the memory", otherRepo, text)
	}

	// mom_workstream_set with "dir" (no explicit project_id) resolves the
	// same directory's project, confirmed via the project it reports back.
	wsLine := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_workstream_set","arguments":{` +
		`"goal":"dir arg workstream proof","dir":"` + otherRepo + `"}}}`
	wsResult := runOne(t, socketPath, wsLine)
	if isErr, _ := wsResult["isError"].(bool); isErr {
		t.Fatalf("mom_workstream_set with dir unexpectedly errored: %s", firstContentText(t, wsResult))
	}
	if text := firstContentText(t, wsResult); !strings.Contains(text, otherProject) {
		t.Fatalf("mom_workstream_set with dir=%s: result = %q, want it to mention project %s", otherRepo, text, otherProject)
	}
}
