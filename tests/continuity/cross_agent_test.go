// Package continuity_test is the end-to-end acceptance test for bd task
// mom-n2k.4 (MOM_IMPLEMENTATION_PLAN_v2.md §23, §50, §59): "a task started
// in Claude continues in Codex with no manual context transfer, and vice
// versa; switching model or harness loses no durable knowledge."
//
// Existing coverage already proves adjacent but distinct properties:
//   - internal/hooks/claude and internal/hooks/codex's acceptance_test.go
//     (mom-5we.5) prove each hook independently contacts the daemon and
//     that two DIFFERENT projects never bleed into each other.
//   - internal/daemon/concurrency_test.go's TestServe_ConcurrentLoad
//     (mom-5we.7) proves Claude and Codex sessions can hit the daemon
//     SIMULTANEOUSLY without corruption, but every session there writes
//     and reads its own distinct marker — it never asserts that one
//     session's write becomes visible in a *different, later* session's
//     automatic context.
//
// Neither proves the thing this task's acceptance criteria actually
// names: a SEQUENTIAL handoff, where knowledge recorded under one
// harness is retrieved — via automatic context injection and via `mom
// handoff` — by a subsequent session under the OTHER harness, on the
// same project and workstream, with a coherent (non-torn) knowledge
// revision throughout. This file adds exactly that, once, in both
// directions (Claude→Codex and Codex→Claude), against a real daemon over
// a real Unix socket and the real hook Run functions — following the
// same real-repo/real-daemon approach as tests/hygiene's regression test.
package continuity_test

import (
	"context"
	"database/sql"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mom/internal/config"
	"mom/internal/daemon"
	"mom/internal/db"
	"mom/internal/hooks/claude"
	"mom/internal/hooks/codex"
	"mom/internal/memory"
	"mom/internal/project"
	"mom/internal/workstream"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=mom-test",
		"GIT_AUTHOR_EMAIL=mom-test@example.com",
		"GIT_COMMITTER_NAME=mom-test",
		"GIT_COMMITTER_EMAIL=mom-test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func newRealRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readme, []byte("# continuity test fixture\n"), 0o644); err != nil {
		t.Fatalf("write fixture README: %v", err)
	}
	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-q", "-m", "initial commit")
	return dir
}

// shortTempDir mirrors tests/hygiene's helper of the same name: a fixed,
// short-prefixed temp dir rather than t.TempDir(), so the XDG_CACHE_HOME it
// produces never pushes the daemon's Unix socket path past sockaddr_un's
// length limit (see mom-d1t).
func shortTempDir(t *testing.T, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		t.Fatalf("create temp dir %s: %v", prefix, err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := (&net.Dialer{Timeout: 50 * time.Millisecond}).Dial("unix", path)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("socket %s never became dialable", path)
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// jsonInput builds a minimal, flat JSON object for a hook's stdin.
func jsonInput(sessionID, cwd string) *strings.Reader {
	return strings.NewReader(`{"session_id":"` + sessionID + `","cwd":"` + strings.ReplaceAll(cwd, `"`, `\"`) + `"}`)
}

// TestCrossAgentContinuity_ClaudeThenCodex_AndReverse is the core
// deliverable for mom-n2k.4: it drives a real daemon over a real socket
// and the real Claude/Codex hook Run functions through a full sequential
// handoff in both directions, on one shared project/workstream, and
// verifies (a) automatic context injection sees the other harness's
// verified knowledge, (b) `mom handoff`'s view (BuildHandoff) shows
// identical shared workstream state regardless of which harness reads it,
// and (c) the knowledge revision reported alongside each context snapshot
// is monotonically non-decreasing and reflects each promotion exactly —
// never a torn read.
func TestCrossAgentContinuity_ClaudeThenCodex_AndReverse(t *testing.T) {
	requireGit(t)

	repoDir := newRealRepo(t)

	dataHome := shortTempDir(t, "mom-cty-data-")
	cacheHome := shortTempDir(t, "mom-cty-cache-")
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("config.NewPaths: %v", err)
	}

	sqlDB, err := db.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.Migrate(sqlDB, paths.DBPath); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}

	cfg := config.DefaultConfig()
	// A single-memory corpus otherwise fails the default MinimumScore
	// threshold (see mom-bbw.16's cold-start fix) — zeroing it here keeps
	// this test about cross-harness continuity, not BM25 calibration,
	// exactly as tests/hygiene does for the same reason.
	cfg.Context.MinimumScore = 0

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dbCtx := context.Background()

	serveErr := make(chan error, 1)
	go func() { serveErr <- daemon.Serve(ctx, paths.SocketPath, sqlDB, &cfg) }()
	waitForSocket(t, paths.SocketPath)
	t.Cleanup(func() {
		cancel()
		<-serveErr
	})

	localStore := project.NewLocalProjectStore(sqlDB)
	projectID, err := project.DetectProjectKeyWithFallback(dbCtx, localStore, repoDir)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback: %v", err)
	}

	branchOut, err := exec.Command("git", "-C", repoDir, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		t.Fatalf("git rev-parse --abbrev-ref HEAD: %v", err)
	}
	branch := strings.TrimSpace(string(branchOut))

	// A shared workstream both harnesses will see identically — created
	// once, up front, standing in for work that was already underway
	// before either session in this test starts.
	wsStore := workstream.NewStore(sqlDB)
	ws := &workstream.Workstream{
		ProjectID:    projectID,
		Branch:       sql.NullString{String: branch, Valid: true},
		Goal:         sql.NullString{String: "ship cross-agent continuity coverage", Valid: true},
		CurrentState: sql.NullString{String: "Claude session about to record a decision", Valid: true},
		NextAction:   sql.NullString{String: "Codex should pick this up next", Valid: true},
		Status:       workstream.StatusActive,
	}
	if err := wsStore.Create(dbCtx, ws); err != nil {
		t.Fatalf("workstream Create: %v", err)
	}

	memStore := memory.NewStore(sqlDB)

	// ---------- Direction 1: Claude records, Codex retrieves ----------

	const claudeSession1 = "cty-claude-1"
	if err := claude.RunSessionStart(jsonInput(claudeSession1, repoDir), discard{}, discard{}); err != nil {
		t.Fatalf("claude.RunSessionStart: %v", err)
	}

	rememberReq := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionRemember,
		Agent:   "claude",
		CWD:     repoDir,
		Session: claudeSession1,
		Remember: &daemon.RememberRequest{
			Type:    "decision",
			Title:   "adopt sqlite WAL mode for the daemon",
			Summary: "WAL mode with a single serialized connection avoids the multi-process locking issues we hit in prototyping",
		},
	}
	rememberResp, err := daemon.Call(ctx, paths.SocketPath, rememberReq, 2*time.Second)
	if err != nil {
		t.Fatalf("remember call: %v", err)
	}
	if rememberResp.Error != nil {
		t.Fatalf("remember rejected: %+v", rememberResp.Error)
	}
	claudeMemoryID := rememberResp.MemoryID
	if claudeMemoryID == "" {
		t.Fatalf("remember response carried no memory id: %+v", rememberResp)
	}

	// Freshly created memories start as "candidate" (§9's default) and
	// are invisible to automatic retrieval for every session, including
	// their own creator (mom-n2k.3) — promote it the same way an
	// "explicit agent decision" (§21.2) would, and confirm the revision
	// genuinely bumps as a result (creation alone does not bump it).
	revBefore, err := memory.GetRevision(dbCtx, sqlDB)
	if err != nil {
		t.Fatalf("GetRevision before promotion: %v", err)
	}
	if err := memStore.TransitionStatus(dbCtx, claudeMemoryID, memory.StatusVerified); err != nil {
		t.Fatalf("TransitionStatus to verified: %v", err)
	}
	revAfterPromotion, err := memory.GetRevision(dbCtx, sqlDB)
	if err != nil {
		t.Fatalf("GetRevision after promotion: %v", err)
	}
	if revAfterPromotion <= revBefore {
		t.Fatalf("promoting a memory to verified did not bump the revision: before=%d after=%d", revBefore, revAfterPromotion)
	}

	if err := claude.RunStop(jsonInput(claudeSession1, repoDir), discard{}, discard{}); err != nil {
		t.Fatalf("claude.RunStop: %v", err)
	}
	if err := claude.RunSessionEnd(jsonInput(claudeSession1, repoDir), discard{}, discard{}); err != nil {
		t.Fatalf("claude.RunSessionEnd: %v", err)
	}

	// A brand-new Codex session, same repo/branch, no manual context
	// transfer of any kind — it must see Claude's verified decision.
	const codexSession1 = "cty-codex-1"
	if err := codex.RunSessionStart(jsonInput(codexSession1, repoDir), discard{}, discard{}); err != nil {
		t.Fatalf("codex.RunSessionStart: %v", err)
	}

	contextReq := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionContext,
		Agent:   "codex",
		CWD:     repoDir,
		Session: codexSession1,
		// FTS5 MATCH treats plain space-separated text as an implicit
		// AND of every term (internal/retrieval/search.go), so the
		// prompt must use only words that literally co-occur in the
		// memory's indexed title/summary text.
		Prompt: "sqlite WAL",
	}
	contextResp, err := daemon.Call(ctx, paths.SocketPath, contextReq, 2*time.Second)
	if err != nil {
		t.Fatalf("context call (codex session 1): %v", err)
	}
	if contextResp.Error != nil {
		t.Fatalf("context rejected: %+v", contextResp.Error)
	}
	if !containsID(contextResp.Memories, claudeMemoryID) {
		t.Fatalf("Codex session's automatic context did not include Claude's verified memory %s; got memories=%v context=%q",
			claudeMemoryID, contextResp.Memories, contextResp.Context)
	}
	if contextResp.Revision < revAfterPromotion {
		t.Fatalf("Codex session's context snapshot revision (%d) is older than the known post-promotion revision (%d): torn read",
			contextResp.Revision, revAfterPromotion)
	}

	// mom handoff, read from Codex's side, must show the exact same
	// shared workstream state Claude last left it in.
	handoff1, err := workstream.BuildHandoff(dbCtx, sqlDB, projectID, branch)
	if err != nil {
		t.Fatalf("BuildHandoff (after Claude, read by Codex): %v", err)
	}
	if handoff1.Goal != "ship cross-agent continuity coverage" {
		t.Fatalf("handoff goal mismatch after Claude->Codex handoff: got %q", handoff1.Goal)
	}
	if handoff1.Outstanding != "Codex should pick this up next" {
		t.Fatalf("handoff outstanding mismatch after Claude->Codex handoff: got %q", handoff1.Outstanding)
	}

	// ---------- Direction 2: Codex records, Claude retrieves ----------

	rememberReq2 := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionRemember,
		Agent:   "codex",
		CWD:     repoDir,
		Session: codexSession1,
		Remember: &daemon.RememberRequest{
			Type:    "decision",
			Title:   "retry busy-locked memories writes with backoff",
			Summary: "SQLITE_LOCKED from the FTS5 sync trigger is retried at the application level up to the configured busy budget",
		},
	}
	rememberResp2, err := daemon.Call(ctx, paths.SocketPath, rememberReq2, 2*time.Second)
	if err != nil {
		t.Fatalf("remember call (codex): %v", err)
	}
	if rememberResp2.Error != nil {
		t.Fatalf("remember rejected (codex): %+v", rememberResp2.Error)
	}
	codexMemoryID := rememberResp2.MemoryID
	if codexMemoryID == "" {
		t.Fatalf("codex remember response carried no memory id: %+v", rememberResp2)
	}
	if err := memStore.TransitionStatus(dbCtx, codexMemoryID, memory.StatusVerified); err != nil {
		t.Fatalf("TransitionStatus to verified (codex memory): %v", err)
	}
	revAfterCodexPromotion, err := memory.GetRevision(dbCtx, sqlDB)
	if err != nil {
		t.Fatalf("GetRevision after codex promotion: %v", err)
	}
	if revAfterCodexPromotion <= revAfterPromotion {
		t.Fatalf("codex's promotion did not further bump the revision: prior=%d after=%d", revAfterPromotion, revAfterCodexPromotion)
	}

	ws.CurrentState = sql.NullString{String: "Codex recorded a retry-backoff decision", Valid: true}
	ws.NextAction = sql.NullString{String: "Claude should verify the retry budget end to end", Valid: true}
	if err := wsStore.Update(dbCtx, ws); err != nil {
		t.Fatalf("workstream Update (codex side): %v", err)
	}

	if err := codex.RunSessionEnd(jsonInput(codexSession1, repoDir), discard{}, discard{}); err != nil {
		t.Fatalf("codex.RunSessionEnd: %v", err)
	}

	const claudeSession2 = "cty-claude-2"
	if err := claude.RunSessionStart(jsonInput(claudeSession2, repoDir), discard{}, discard{}); err != nil {
		t.Fatalf("claude.RunSessionStart (session 2): %v", err)
	}

	contextReq2 := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionContext,
		Agent:   "claude",
		CWD:     repoDir,
		Session: claudeSession2,
		Prompt:  "retry busy",
	}
	contextResp2, err := daemon.Call(ctx, paths.SocketPath, contextReq2, 2*time.Second)
	if err != nil {
		t.Fatalf("context call (claude session 2): %v", err)
	}
	if contextResp2.Error != nil {
		t.Fatalf("context rejected (session 2): %+v", contextResp2.Error)
	}
	if !containsID(contextResp2.Memories, codexMemoryID) {
		t.Fatalf("Claude's second session did not see Codex's verified memory %s; got memories=%v context=%q",
			codexMemoryID, contextResp2.Memories, contextResp2.Context)
	}
	// The original Claude-authored memory must still be durably present
	// and retrievable too — switching harness must lose nothing.
	getReq := daemon.Request{
		Version:  daemon.CurrentVersion,
		Action:   daemon.ActionGet,
		MemoryID: claudeMemoryID,
	}
	getResp, err := daemon.Call(ctx, paths.SocketPath, getReq, 2*time.Second)
	if err != nil {
		t.Fatalf("get call for original Claude memory: %v", err)
	}
	if getResp.Error != nil || getResp.Memory == nil {
		t.Fatalf("Claude's original memory %s is no longer retrievable after switching harnesses: resp=%+v", claudeMemoryID, getResp)
	}
	if contextResp2.Revision < revAfterCodexPromotion {
		t.Fatalf("Claude session 2's context snapshot revision (%d) is older than the known post-promotion revision (%d): torn read",
			contextResp2.Revision, revAfterCodexPromotion)
	}
	if contextResp2.Revision < contextResp.Revision {
		t.Fatalf("knowledge revision went backwards across the sequence: session1=%d session2=%d", contextResp.Revision, contextResp2.Revision)
	}

	handoff2, err := workstream.BuildHandoff(dbCtx, sqlDB, projectID, branch)
	if err != nil {
		t.Fatalf("BuildHandoff (after Codex, read by Claude): %v", err)
	}
	if handoff2.Done != "Codex recorded a retry-backoff decision" {
		t.Fatalf("handoff done/current-state mismatch after Codex->Claude handoff: got %q", handoff2.Done)
	}
	if handoff2.Outstanding != "Claude should verify the retry budget end to end" {
		t.Fatalf("handoff outstanding mismatch after Codex->Claude handoff: got %q", handoff2.Outstanding)
	}

	if err := claude.RunSessionEnd(jsonInput(claudeSession2, repoDir), discard{}, discard{}); err != nil {
		t.Fatalf("claude.RunSessionEnd (session 2): %v", err)
	}
}

func containsID(ids []string, target string) bool {
	for _, id := range ids {
		if id == target {
			return true
		}
	}
	return false
}
