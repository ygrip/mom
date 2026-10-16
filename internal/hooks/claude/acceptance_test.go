// acceptance_test.go is mom-5we.5's dedicated QA pass over
// MOM_IMPLEMENTATION_PLAN_v2.md §38.5's six hook invariants. It
// deliberately does NOT re-prove what this package's other *_test.go files
// already cover well (malformed-stdin safety exists per-hook in every
// sessionstart_test.go/userpromptsubmit_test.go/posttooluse_test.go/
// stop_test.go/sessionend_test.go/precompact_test.go, and
// TestRunPostToolUse_IsCheap already covers invariant 6 for Claude). It
// adds exactly the three gaps identified against §38.5's own wording:
//
//  1. "hook always attempts Mom" — every existing test proves this only by
//     checking an EFFECT of the daemon call (a journal row, a session row,
//     a recovery file). TestAllHooks_AlwaysContactDaemon instead proves the
//     wire-level contact itself, via a real Unix-socket listener that
//     counts requests received — a hook silently skipping the daemon call
//     under some future refactor could still pass every effect-only test if
//     it fell through to, say, writing a recovery event unconditionally,
//     but cannot pass a call count of exactly one.
//  2. "correct project passed to Mom" — existing tests (parity_test.go,
//     userpromptsubmit_test.go) prove retrieval/registration work against
//     ONE cwd at a time; nothing in this package proves TWO distinct real
//     git repos resolve to two DISTINCT project identities with no
//     cross-project bleed of retrieved memory.
//  3. "hook output respects context size" — existing UserPromptSubmit tests
//     only prove non-empty-vs-empty stdout; TestUserPromptSubmit_
//     LargeCorpus_StdoutRespectsHardBudget seeds a corpus too large to fit
//     under the real default hard token budget and checks the HOOK's
//     actual stdout, not just internal/retrieval.Render's own
//     already-tested budgeting, stays within it end to end.
package claude

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mom/internal/config"
	"mom/internal/daemon"
	"mom/internal/memory"
	"mom/internal/project"
)

// startCountingDaemon starts a bare Unix-socket listener at
// paths.SocketPath that speaks just enough of the daemon wire protocol
// (protocol.go/server.go's one-JSON-Request-in, one-JSON-Response-out
// framing) to prove contact was made: it accepts a connection, decodes one
// Request, and — only on a SUCCESSFUL decode (a genuine Request was
// actually sent, as opposed to e.g. waitForSocket's own bare connect-and-
// close connectivity probe, which never writes anything and must not be
// mistaken for a hook's real call) — atomically increments the returned
// counter and writes back a single well-formed empty Response before
// closing. This is a materially stronger proof of invariant (1) than any
// effect-only test: it directly observes the wire-level call, rather than
// inferring it from a side effect that could in principle be produced some
// other way.
func startCountingDaemon(t *testing.T, paths config.Paths) *int64 {
	t.Helper()
	ln, err := net.Listen("unix", paths.SocketPath)
	if err != nil {
		t.Fatalf("listen %s: %v", paths.SocketPath, err)
	}
	t.Cleanup(func() { ln.Close() })

	var count int64
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var req daemon.Request
				if err := json.NewDecoder(conn).Decode(&req); err != nil {
					return
				}
				atomic.AddInt64(&count, 1)
				_ = json.NewEncoder(conn).Encode(daemon.Response{})
			}()
		}
	}()

	waitForSocket(t, paths.SocketPath)
	return &count
}

// contactCase names one hook function this file's call-counting test
// drives, plus a stdin payload guaranteed to give that hook something to
// send (e.g. PostToolUse needs a recognized tool so its own
// read-only-tool short-circuit — a deliberate, documented, separate
// exception; see TestRunPostToolUse_ReadOnlyTool_NoEventNoRecovery — never
// triggers here).
type contactCase struct {
	name string
	// wantCalls is the number of separate daemon requests this hook always
	// makes on this invocation. Most make exactly 1. Two make two, in both
	// cases by their own documented design rather than by accident:
	//
	//   - RunSessionEnd: an "event" journal write and a separate
	//     "session_end" finalize.
	//   - RunPreCompact: an "event" journal write and a separate
	//     "session_block" read, which fetches the [MOM] block to re-state
	//     durable context before the conversation is summarized.
	//
	// Both calls in each pair are genuine unconditional attempts to
	// contact Mom, so 2 is the correct invariant-(1) expectation there.
	wantCalls int64
	stdin     func(cwd string) string
	run       func(stdin string) error
}

func allContactCases() []contactCase {
	return []contactCase{
		{
			name:      "RunSessionStart",
			wantCalls: 1,
			stdin:     func(cwd string) string { return fmt.Sprintf(`{"session_id":"cnt-ss","cwd":%q}`, cwd) },
			run: func(in string) error {
				var o, e bytes.Buffer
				return RunSessionStart(strings.NewReader(in), &o, &e)
			},
		},
		{
			name:      "RunUserPromptSubmit",
			wantCalls: 1,
			stdin: func(cwd string) string {
				return fmt.Sprintf(`{"session_id":"cnt-ups","cwd":%q,"prompt":"narwhal"}`, cwd)
			},
			run: func(in string) error {
				var o, e bytes.Buffer
				return RunUserPromptSubmit(strings.NewReader(in), &o, &e)
			},
		},
		{
			name:      "RunPostToolUse",
			wantCalls: 1,
			stdin: func(cwd string) string {
				return fmt.Sprintf(`{"session_id":"cnt-ptu","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"a.go"}}`, cwd)
			},
			run: func(in string) error {
				var o, e bytes.Buffer
				return RunPostToolUse(strings.NewReader(in), &o, &e)
			},
		},
		{
			name:      "RunStop",
			wantCalls: 1,
			stdin: func(cwd string) string {
				return fmt.Sprintf(`{"session_id":"cnt-stop","cwd":%q,"files_touched":["a.go"],"test_state":"passed"}`, cwd)
			},
			run: func(in string) error {
				var o, e bytes.Buffer
				return RunStop(strings.NewReader(in), &o, &e)
			},
		},
		{
			name:      "RunSessionEnd",
			wantCalls: 2,
			stdin:     func(cwd string) string { return fmt.Sprintf(`{"session_id":"cnt-se","cwd":%q}`, cwd) },
			run: func(in string) error {
				var o, e bytes.Buffer
				return RunSessionEnd(strings.NewReader(in), &o, &e)
			},
		},
		{
			name:      "RunPreCompact",
			wantCalls: 2,
			stdin:     func(cwd string) string { return fmt.Sprintf(`{"session_id":"cnt-pc","cwd":%q}`, cwd) },
			run: func(in string) error {
				var o, e bytes.Buffer
				return RunPreCompact(strings.NewReader(in), &o, &e)
			},
		},
	}
}

// TestAllHooks_AlwaysContactDaemon covers invariant (1) — "hook always
// attempts Mom" — for all six Claude hooks: each is run once against a
// dedicated counting daemon and must produce exactly its documented number
// of wire-level requests (see contactCase.wantCalls) — not zero (a
// silently-skipped call) and not more (an unexpected retry/duplicate call).
func TestAllHooks_AlwaysContactDaemon(t *testing.T) {
	for _, c := range allContactCases() {
		t.Run(c.name, func(t *testing.T) {
			paths := setHookXDGEnv(t)
			count := startCountingDaemon(t, paths)
			cwd := hookCWD(t)

			if err := c.run(c.stdin(cwd)); err != nil {
				t.Fatalf("%s returned error: %v", c.name, err)
			}
			if got := atomic.LoadInt64(count); got != c.wantCalls {
				t.Errorf("%s: daemon received %d request(s), want exactly %d (hook must always attempt Mom)", c.name, got, c.wantCalls)
			}
		})
	}
}

// distinctHookCWD is like hookCWD but writes marker into the repo's
// README, guaranteeing two calls within the same test produce distinct git
// root-commit hashes (and therefore distinct
// project.GitFingerprint/project ids) regardless of git's one-second
// commit-timestamp resolution — two hookCWD() calls issued within the same
// wall-clock second, with byte-identical content/author/committer/message,
// could otherwise coincidentally produce the same commit hash and defeat
// the very cross-project distinctness this file's tests are checking for.
func distinctHookCWD(t *testing.T, marker string) string {
	t.Helper()
	dir := t.TempDir()

	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	run("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hook test repo: "+marker+"\n"), 0o600); err != nil {
		t.Fatalf("write README.md in %s: %v", dir, err)
	}
	run("add", "-A")
	run("-c", "user.email=hooktest@example.com", "-c", "user.name=hook test", "commit", "-q", "-m", "init "+marker)

	return dir
}

// TestSessionStart_TwoRepos_ResolveDistinctProjectIDs covers invariant (2)
// — "correct project passed to Mom" — at the level §38.5 asks for: two
// distinct real git repositories, run through the real SessionStart hook
// against the same daemon/db, must resolve to two distinct, non-empty
// project ids (inspected directly via project.SessionStore, not merely
// "the call succeeded"). No existing test in this package checks two
// different cwds against each other this way.
func TestSessionStart_TwoRepos_ResolveDistinctProjectIDs(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)

	repoA := distinctHookCWD(t, "proj-a")
	repoB := distinctHookCWD(t, "proj-b")

	stdinA := strings.NewReader(fmt.Sprintf(`{"session_id":"proj-a-ses","cwd":%q}`, repoA))
	var outA, errA bytes.Buffer
	if err := RunSessionStart(stdinA, &outA, &errA); err != nil {
		t.Fatalf("RunSessionStart(repoA): %v", err)
	}
	stdinB := strings.NewReader(fmt.Sprintf(`{"session_id":"proj-b-ses","cwd":%q}`, repoB))
	var outB, errB bytes.Buffer
	if err := RunSessionStart(stdinB, &outB, &errB); err != nil {
		t.Fatalf("RunSessionStart(repoB): %v", err)
	}

	sessions := project.NewSessionStore(sqlDB)
	sessA, err := sessions.GetSession(context.Background(), "proj-a-ses")
	if err != nil {
		t.Fatalf("GetSession(proj-a-ses): %v", err)
	}
	sessB, err := sessions.GetSession(context.Background(), "proj-b-ses")
	if err != nil {
		t.Fatalf("GetSession(proj-b-ses): %v", err)
	}

	if sessA.ProjectID == "" || sessB.ProjectID == "" {
		t.Fatalf("expected non-empty resolved project ids, got A=%q B=%q", sessA.ProjectID, sessB.ProjectID)
	}
	if sessA.ProjectID == sessB.ProjectID {
		t.Errorf("two distinct git repos resolved to the SAME project id %q — cross-project bleed", sessA.ProjectID)
	}
}

// TestUserPromptSubmit_TwoProjects_NoMemoryBleed is the sharper half of
// invariant (2): it is not enough that two repos resolve to different
// project ids in isolation — a memory scoped to project A's resolved id
// must actually surface for project A's own prompts and must NOT surface
// for project B's, proving no cross-project bleed in the real retrieval
// path a hook exercises (internal/daemon/dispatch.go's dispatchContext,
// via internal/retrieval's ScopeScore hard exclusion).
func TestUserPromptSubmit_TwoProjects_NoMemoryBleed(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)

	repoA := distinctHookCWD(t, "bleed-a")
	repoB := distinctHookCWD(t, "bleed-b")

	// Resolve project A's real project id first via the actual hook, so
	// the seeded memory below is scoped to exactly what dispatchContext
	// will later detect for repoA — not a guessed/hand-rolled key.
	ssStdin := strings.NewReader(fmt.Sprintf(`{"session_id":"bleed-ss-a","cwd":%q}`, repoA))
	var ssOut, ssErr bytes.Buffer
	if err := RunSessionStart(ssStdin, &ssOut, &ssErr); err != nil {
		t.Fatalf("RunSessionStart(repoA): %v", err)
	}
	sessA, err := project.NewSessionStore(sqlDB).GetSession(context.Background(), "bleed-ss-a")
	if err != nil {
		t.Fatalf("GetSession(bleed-ss-a): %v", err)
	}
	if sessA.ProjectID == "" {
		t.Fatalf("repoA resolved an empty project id")
	}

	store := memory.NewStore(sqlDB)
	m := &memory.Memory{
		ID:        "D-ISOL",
		Type:      memory.TypeDecision,
		Status:    memory.StatusVerified,
		Title:     "isolatedterm isolatedterm",
		Summary:   "isolatedterm isolatedterm summary",
		ProjectID: sql.NullString{String: sessA.ProjectID, Valid: true},
	}
	if err := store.Create(context.Background(), m); err != nil {
		t.Fatalf("seed project-A-scoped memory: %v", err)
	}

	// Project A's own prompt must retrieve its own scoped memory.
	promptA := strings.NewReader(fmt.Sprintf(`{"session_id":"bleed-a-prompt","cwd":%q,"prompt":"isolatedterm"}`, repoA))
	var outA, errAOut bytes.Buffer
	if err := RunUserPromptSubmit(promptA, &outA, &errAOut); err != nil {
		t.Fatalf("RunUserPromptSubmit(repoA): %v", err)
	}
	if !strings.Contains(outA.String(), "D-ISOL") {
		t.Errorf("project A's own scoped memory did not surface in its own context: %q", outA.String())
	}

	// The exact same prompt text from project B must NOT see it.
	promptB := strings.NewReader(fmt.Sprintf(`{"session_id":"bleed-b-prompt","cwd":%q,"prompt":"isolatedterm"}`, repoB))
	var outB, errBOut bytes.Buffer
	if err := RunUserPromptSubmit(promptB, &outB, &errBOut); err != nil {
		t.Fatalf("RunUserPromptSubmit(repoB): %v", err)
	}
	if strings.Contains(outB.String(), "D-ISOL") {
		t.Errorf("project A's scoped memory bled into project B's context: %q", outB.String())
	}
}

// TestUserPromptSubmit_LargeCorpus_StdoutRespectsHardBudget covers
// invariant (5) — "hook output respects context size" — end to end: it
// seeds a corpus of memories whose combined rendered size vastly exceeds
// the real default hard token budget (config.DefaultConfig's
// Context.MaxTokens = 500), runs the real RunUserPromptSubmit hook against
// it, and checks the HOOK's actual stdout — not internal/retrieval.
// Render's own, separately-tested output — stays at or under that budget.
// This is deliberately distinct from internal/retrieval's own Render tests
// (which prove the renderer itself respects the budget in isolation): this
// test proves nothing between Render and the hook's stdout — the extra
// fmt.Fprintln wrapping, in particular — silently reintroduces unbounded
// content.
func TestUserPromptSubmit_LargeCorpus_StdoutRespectsHardBudget(t *testing.T) {
	paths := setHookXDGEnv(t)

	// Real defaults for TargetTokens/MaxTokens (200/500) are kept exactly
	// as config.DefaultConfig sets them, since those are what this test
	// checks; MinimumScore/MaxMemories are loosened only so a large corpus
	// reliably clears ranking and reaches Render at all.
	sqlDB := newMigratedDB(t)
	cfg := config.DefaultConfig()
	cfg.Context.MinimumScore = 0
	cfg.Context.MaxMemories = 20

	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() { serveErr <- daemon.Serve(ctx, paths.SocketPath, sqlDB, &cfg) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-serveErr:
		case <-time.After(5 * time.Second):
			t.Fatal("daemon.Serve did not return within 5s of shutdown")
		}
	})
	waitForSocket(t, paths.SocketPath)

	store := memory.NewStore(sqlDB)
	longText := strings.Repeat("budgetterm ", 40)
	for i := 0; i < 20; i++ {
		m := &memory.Memory{
			ID:      fmt.Sprintf("D-BUD-%02d", i),
			Type:    memory.TypeDecision,
			Status:  memory.StatusVerified,
			Title:   fmt.Sprintf("budgetterm %d %s", i, longText),
			Summary: fmt.Sprintf("budgetterm %d summary %s", i, longText),
		}
		if err := store.Create(context.Background(), m); err != nil {
			t.Fatalf("seed memory %d: %v", i, err)
		}
	}

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"budget-1","cwd":%q,"prompt":"budgetterm"}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer
	if err := RunUserPromptSubmit(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunUserPromptSubmit returned error: %v", err)
	}
	if stdout.Len() == 0 {
		t.Fatal("RunUserPromptSubmit produced empty stdout despite 20 relevant seeded memories")
	}

	// Mirror internal/retrieval.Render's own crude ~4-chars/token estimate
	// to check the hook's actual stdout against the configured hard
	// budget, the same heuristic Render itself uses to decide what to keep.
	estimated := (len(strings.TrimRight(stdout.String(), "\n")) + 3) / 4
	if estimated > cfg.Context.MaxTokens {
		t.Errorf("RunUserPromptSubmit stdout estimated at %d tokens from a 20-memory corpus, want at or under the hard budget of %d (cfg.Context.MaxTokens)", estimated, cfg.Context.MaxTokens)
	}
}
