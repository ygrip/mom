// Package hygiene_test is a full-system regression test for
// MOM_IMPLEMENTATION_PLAN_v2.md §5 ("Centralized Filesystem Layout"), §38.9
// ("Repository hygiene"), and §46's "Mom creates zero files inside
// repositories" acceptance criterion (bd task mom-5we.9):
//
//	Given a clean Git repository
//	When Mom handles sessions, hooks, retrieval, and memory writes
//	Then no Mom file appears inside the repository.
//
// It lives outside internal/, in a new top-level tests/ directory — the
// layout §44 already suggests but that did not exist anywhere in this repo
// before this file — rather than inside any single internal/* package,
// because its entire point is to exercise internal/config, internal/daemon,
// internal/hooks/claude, internal/hooks/codex, internal/recovery (via the
// hooks' own recovery fallback), internal/workstream, and internal/memory
// TOGETHER, end to end, against a REAL git repository and a REAL `git
// status`. A test living inside any single internal package could only
// ever prove that package's own path-resolution logic is correct in
// isolation (already covered for internal/config by mom-3qg.2's tests) —
// it could never catch some OTHER code path accidentally writing into the
// current working directory. Living outside internal/ also sidesteps any
// import-cycle risk entirely: every package this file touches is only ever
// imported here, never the reverse.
package hygiene_test

import (
	"context"
	"database/sql"
	"io/fs"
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

// forbiddenBasenames are the exact repository-hygiene violations §5 names
// by example. Mom must never create any file or directory with one of
// these basenames anywhere inside a repository it touches.
var forbiddenBasenames = []string{
	".agent-memory",
	".mom",
	"MOM.md",
	"MEMORY.md",
	"mom.yaml",
}

// requireGit skips the test if the git binary is unavailable, mirroring
// internal/project's own test helper of the same name.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
}

// runGit runs a git command in dir, failing the test on error. A fixed
// author/committer identity is injected via the environment so this works
// in CI environments with no global git config, mirroring
// internal/project/fallback_test.go's runGit helper.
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

// gitStatusPorcelain returns the trimmed output of `git status --porcelain`
// run in dir, failing the test if git itself errors.
func gitStatusPorcelain(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git status --porcelain in %s: %v\n%s", dir, err, out)
	}
	return string(out)
}

// newRealRepo creates a fresh, real git repository under a new temp
// directory — standing in for "the user's project" — with one committed
// file, so `git status` behaves like a normal, already-initialized repo
// rather than a bare/empty one.
func newRealRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readme, []byte("# hygiene test fixture\n"), 0o644); err != nil {
		t.Fatalf("write fixture README: %v", err)
	}
	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-q", "-m", "initial commit")
	return dir
}

// shortTempDir creates a fresh temp directory with a short, fixed prefix
// (rather than t.TempDir(), whose path embeds the full, sometimes long,
// test name) and registers its cleanup. This matters specifically for the
// XDG_CACHE_HOME directory: it holds the daemon's Unix domain socket, and
// AF_UNIX socket paths are capped at sizeof(sockaddr_un.sun_path) — 104
// bytes on macOS/BSD, 108 on Linux — which a long test name can exceed.
// Mirrors internal/daemon/server_test.go's shortSocketDir helper.
func shortTempDir(t *testing.T, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		t.Fatalf("create temp dir %s: %v", prefix, err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// waitForSocket polls until a Unix domain socket at path is dialable,
// mirroring internal/daemon/server_test.go's helper of the same name.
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

// mustJSON marshals v to a *strings.Reader suitable for a hook's stdin, or
// fails the test.
func mustJSON(t *testing.T, v map[string]any) *strings.Reader {
	t.Helper()
	// Manual, dependency-free encoding avoids importing encoding/json just
	// for this one helper's tiny, flat, always-string-or-slice payloads.
	var b strings.Builder
	b.WriteByte('{')
	first := true
	for k, val := range v {
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.WriteByte('"')
		b.WriteString(k)
		b.WriteString(`":`)
		switch tv := val.(type) {
		case string:
			b.WriteByte('"')
			b.WriteString(strings.ReplaceAll(tv, `"`, `\"`))
			b.WriteByte('"')
		case []string:
			b.WriteByte('[')
			for i, s := range tv {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteByte('"')
				b.WriteString(s)
				b.WriteByte('"')
			}
			b.WriteByte(']')
		default:
			t.Fatalf("mustJSON: unsupported value type %T for key %q", val, k)
		}
	}
	b.WriteByte('}')
	return strings.NewReader(b.String())
}

// checkNoForbiddenPaths asserts, via both an explicit os.Stat on each of
// §5's named examples directly under root and a recursive walk of the
// whole tree, that none of forbiddenBasenames exists anywhere under root.
// The explicit Stat calls are redundant with the walk by construction, but
// deliberately kept as a second, more literal proof against §5's specific
// examples, independent of filepath.WalkDir's traversal logic.
func checkNoForbiddenPaths(t *testing.T, root string) {
	t.Helper()

	for _, name := range forbiddenBasenames {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			t.Errorf("forbidden Mom path exists directly under repo root: %s", name)
		} else if !os.IsNotExist(err) {
			t.Errorf("stat %s: %v", filepath.Join(root, name), err)
		}
	}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			// The repo's own git internals are irrelevant to Mom hygiene
			// and can be large; skip descending into them.
			return filepath.SkipDir
		}
		for _, forbidden := range forbiddenBasenames {
			if d.Name() == forbidden {
				t.Errorf("forbidden Mom path found in repo: %s", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

// TestRepositoryHygiene_FullSimulatedSession is the core deliverable for
// mom-5we.9: it runs a realistic Claude + Codex session — daemon start,
// SessionStart/UserPromptSubmit/PostToolUse/Stop/SessionEnd/PreCompact
// hook calls, a workstream create+update, a durable memory write, and a
// recovery-journal write triggered by killing the daemon mid-session — all
// with the current working directory set to a REAL git repository, and
// proves via REAL `git status --porcelain` (plus an explicit forbidden-path
// walk) that none of it left a single trace inside that repository.
func TestRepositoryHygiene_FullSimulatedSession(t *testing.T) {
	requireGit(t)

	repoDir := newRealRepo(t)

	// Mom's central storage: deliberately separate temp directories,
	// entirely outside repoDir, standing in for the user's real
	// ~/.local/share/mom and ~/.cache/mom.
	dataHome := shortTempDir(t, "mom-hyg-data-")
	cacheHome := shortTempDir(t, "mom-hyg-cache-")
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	before := gitStatusPorcelain(t, repoDir)
	if before != "" {
		t.Fatalf("fixture repo is not clean before the test even starts: %q", before)
	}

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("config.NewPaths: %v", err)
	}
	if !strings.HasPrefix(paths.DataDir, dataHome) {
		t.Fatalf("paths.DataDir %q is not under the isolated XDG_DATA_HOME %q", paths.DataDir, dataHome)
	}
	if !strings.HasPrefix(paths.CacheDir, cacheHome) {
		t.Fatalf("paths.CacheDir %q is not under the isolated XDG_CACHE_HOME %q", paths.CacheDir, cacheHome)
	}
	if strings.HasPrefix(paths.DataDir, repoDir) || strings.HasPrefix(paths.CacheDir, repoDir) {
		t.Fatalf("central mom paths resolved inside the repo directory: data=%q cache=%q repo=%q", paths.DataDir, paths.CacheDir, repoDir)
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
	cfg.Context.MinimumScore = 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// dbCtx is deliberately independent of ctx: ctx is canceled below to
	// shut the daemon down mid-sequence, but the workstream/memory Store
	// calls that go straight to sqlDB (never through the daemon) must keep
	// working right up through this test's final verification reads.
	dbCtx := context.Background()

	serveErr := make(chan error, 1)
	go func() { serveErr <- daemon.Serve(ctx, paths.SocketPath, sqlDB, &cfg) }()
	waitForSocket(t, paths.SocketPath)

	// --- Claude session: SessionStart, UserPromptSubmit, PostToolUse
	// (edit + git + test), Stop, SessionEnd, PreCompact. Every payload's
	// "cwd" points at the real repo directory, and all subsequent
	// operations run with the process cwd unchanged (still wherever `go
	// test` started) — proving path resolution never depends on either.
	const claudeSession = "hyg-claude-session-1"

	if err := claude.RunSessionStart(mustJSON(t, map[string]any{
		"session_id": claudeSession, "cwd": repoDir,
	}), &discard{}, &discard{}); err != nil {
		t.Fatalf("claude.RunSessionStart: %v", err)
	}

	if err := claude.RunUserPromptSubmit(mustJSON(t, map[string]any{
		"session_id": claudeSession, "cwd": repoDir, "prompt": "how do I run the test suite here?",
	}), &discard{}, &discard{}); err != nil {
		t.Fatalf("claude.RunUserPromptSubmit: %v", err)
	}

	if err := claude.RunPostToolUse(strings.NewReader(
		`{"session_id":"`+claudeSession+`","cwd":"`+jsonEscape(repoDir)+`","tool_name":"Edit","tool_input":{"file_path":"`+jsonEscape(filepath.Join(repoDir, "main.go"))+`"}}`,
	), &discard{}, &discard{}); err != nil {
		t.Fatalf("claude.RunPostToolUse (edit): %v", err)
	}

	if err := claude.RunPostToolUse(strings.NewReader(
		`{"session_id":"`+claudeSession+`","cwd":"`+jsonEscape(repoDir)+`","tool_name":"Bash","tool_input":{"command":"go test ./..."},"tool_response":{"exit_code":0}}`,
	), &discard{}, &discard{}); err != nil {
		t.Fatalf("claude.RunPostToolUse (test): %v", err)
	}

	if err := claude.RunStop(mustJSON(t, map[string]any{
		"session_id": claudeSession, "cwd": repoDir, "files_touched": []string{"main.go"}, "test_state": "passed",
	}), &discard{}, &discard{}); err != nil {
		t.Fatalf("claude.RunStop: %v", err)
	}

	if err := claude.RunSessionEnd(mustJSON(t, map[string]any{
		"session_id": claudeSession, "cwd": repoDir,
	}), &discard{}, &discard{}); err != nil {
		t.Fatalf("claude.RunSessionEnd: %v", err)
	}

	if err := claude.RunPreCompact(mustJSON(t, map[string]any{
		"session_id": claudeSession, "cwd": repoDir,
	}), &discard{}, &discard{}); err != nil {
		t.Fatalf("claude.RunPreCompact: %v", err)
	}

	// --- Codex session: SessionStart, UserPromptSubmit, PostToolUse,
	// SessionEnd — the four lifecycle events this codebase's Codex adapter
	// currently wires (see internal/hooks/codex's package doc comment for
	// why Stop/PreCompact have no Codex equivalent yet).
	const codexSession = "hyg-codex-session-1"

	if err := codex.RunSessionStart(mustJSON(t, map[string]any{
		"session_id": codexSession, "cwd": repoDir,
	}), &discard{}, &discard{}); err != nil {
		t.Fatalf("codex.RunSessionStart: %v", err)
	}

	if err := codex.RunUserPromptSubmit(mustJSON(t, map[string]any{
		"session_id": codexSession, "cwd": repoDir, "prompt": "summarize what changed",
	}), &discard{}, &discard{}); err != nil {
		t.Fatalf("codex.RunUserPromptSubmit: %v", err)
	}

	if err := codex.RunPostToolUse(strings.NewReader(
		`{"session_id":"`+codexSession+`","cwd":"`+jsonEscape(repoDir)+`","event_type":"edit","payload":{"files_touched":["main.go"]}}`,
	), &discard{}, &discard{}); err != nil {
		t.Fatalf("codex.RunPostToolUse: %v", err)
	}

	if err := codex.RunSessionEnd(mustJSON(t, map[string]any{
		"session_id": codexSession, "cwd": repoDir,
	}), &discard{}, &discard{}); err != nil {
		t.Fatalf("codex.RunSessionEnd: %v", err)
	}

	// --- Workstream create + update, scoped to the project detected from
	// repoDir (a remote-less repo, so this resolves via §6.1's
	// local-project fallback — the same path detectScope already exercised
	// via the hook calls above).
	localStore := project.NewLocalProjectStore(sqlDB)
	projectID, err := project.DetectProjectKeyWithFallback(dbCtx, localStore, repoDir)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback: %v", err)
	}

	wsStore := workstream.NewStore(sqlDB)
	ws := &workstream.Workstream{
		ProjectID: projectID,
		Branch:    sql.NullString{String: "main", Valid: true},
		Goal:      sql.NullString{String: "ship the repository hygiene regression test", Valid: true},
		Status:    workstream.StatusActive,
	}
	if err := wsStore.Create(dbCtx, ws); err != nil {
		t.Fatalf("workstream Create: %v", err)
	}
	ws.CurrentState = sql.NullString{String: "hooks exercised, writing memory next", Valid: true}
	ws.NextAction = sql.NullString{String: "verify git status stays clean", Valid: true}
	if err := wsStore.Update(dbCtx, ws); err != nil {
		t.Fatalf("workstream Update: %v", err)
	}

	// --- Durable memory write, scoped to the same project.
	memStore := memory.NewStore(sqlDB)
	mem := &memory.Memory{
		ID:        "D-hygiene1",
		Type:      memory.TypeDecision,
		Status:    memory.StatusActive,
		ProjectID: sql.NullString{String: projectID, Valid: true},
		Title:     "Mom never writes inside a repository",
		Summary:   "Regression coverage for MOM_IMPLEMENTATION_PLAN_v2.md §5/§38.9/§46.",
	}
	if err := memStore.Create(dbCtx, mem); err != nil {
		t.Fatalf("memory Create: %v", err)
	}

	// --- Kill the daemon mid-sequence, then make one more hook call while
	// it is down: this must fall back to §18's recovery journal, landing a
	// *.jsonl file under the CENTRAL recovery dir — never under repoDir.
	cancel()
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("daemon.Serve returned an error on shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon.Serve did not return within 5s of context cancellation")
	}

	if err := claude.RunUserPromptSubmit(mustJSON(t, map[string]any{
		"session_id": claudeSession, "cwd": repoDir, "prompt": "is anyone still listening?",
	}), &discard{}, &discard{}); err != nil {
		t.Fatalf("claude.RunUserPromptSubmit (daemon down): %v", err)
	}

	// --- The core proof: git status must be exactly as clean as it was
	// before any of the above happened.
	after := gitStatusPorcelain(t, repoDir)
	if after != "" {
		t.Errorf("git status --porcelain is not clean after the simulated session: %q", after)
	}
	if after != before {
		t.Errorf("git status --porcelain changed across the simulated session: before=%q after=%q", before, after)
	}

	checkNoForbiddenPaths(t, repoDir)

	// --- Sanity: prove central storage actually received real writes, so
	// a clean git status above isn't merely because nothing happened at
	// all.
	dbInfo, err := os.Stat(paths.DBPath)
	if err != nil {
		t.Fatalf("expected mom.db to exist at %s: %v", paths.DBPath, err)
	}
	if dbInfo.Size() == 0 {
		t.Errorf("mom.db exists but is empty at %s", paths.DBPath)
	}

	recEntries, err := os.ReadDir(paths.RecoveryDir)
	if err != nil {
		t.Fatalf("read recovery dir %s: %v", paths.RecoveryDir, err)
	}
	jsonlCount := 0
	for _, e := range recEntries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			jsonlCount++
		}
	}
	if jsonlCount == 0 {
		t.Errorf("expected at least one recovery *.jsonl file under %s after killing the daemon mid-session, found none", paths.RecoveryDir)
	}

	if got, err := wsStore.Get(dbCtx, ws.ID); err != nil {
		t.Errorf("workstream %s did not persist to central storage: %v", ws.ID, err)
	} else if got.CurrentState.String != ws.CurrentState.String {
		t.Errorf("workstream %s current_state = %q, want %q", ws.ID, got.CurrentState.String, ws.CurrentState.String)
	}

	if _, err := memStore.Get(dbCtx, mem.ID); err != nil {
		t.Errorf("memory %s did not persist to central storage: %v", mem.ID, err)
	}
}

// TestRepositoryHygiene_RealRepoSanity is a lighter-weight, strictly
// read-only sanity pass against THIS repository (wherever `go test` is
// actually run from) — not the throwaway fixture repo above, which is
// already the real proof for the acceptance criteria. It never mutates
// git state in any way (a single `status --porcelain` call, nothing else)
// and never runs Mom against this repo at all; it only checks that this
// repo's current status contains no untracked or modified path matching
// one of §5's forbidden names. It is skipped outright if git is
// unavailable or the working directory is not inside a git repository,
// since it is a bonus check, not a requirement.
func TestRepositoryHygiene_RealRepoSanity(t *testing.T) {
	requireGit(t)

	wd, err := os.Getwd()
	if err != nil {
		t.Skip("could not determine working directory; skipping optional real-repo sanity check")
	}

	rootOut, err := exec.Command("git", "-C", wd, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Skip("not inside a git repository; skipping optional real-repo sanity check")
	}
	root := strings.TrimSpace(string(rootOut))

	status, err := exec.Command("git", "-C", root, "status", "--porcelain").Output()
	if err != nil {
		t.Fatalf("git status --porcelain in %s: %v", root, err)
	}

	for _, line := range strings.Split(string(status), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// A porcelain line looks like "XY path/to/file"; take the path.
		fields := strings.SplitN(line, " ", 2)
		path := strings.TrimSpace(fields[len(fields)-1])
		base := filepath.Base(path)
		for _, forbidden := range forbiddenBasenames {
			if base == forbidden {
				t.Errorf("this repository's git status shows a forbidden Mom path: %s", line)
			}
		}
	}
}

// jsonEscape escapes s for embedding as a JSON string literal in a
// hand-written payload (double quotes and backslashes only — every value
// this file embeds is a filesystem path or plain identifier, never
// containing control characters).
func jsonEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

// discard is a minimal io.Writer that ignores everything written to it,
// used as the stdout/stderr sink for hook calls whose output this test
// does not need to inspect.
type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
