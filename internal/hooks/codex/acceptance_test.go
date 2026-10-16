// acceptance_test.go is mom-5we.5's dedicated QA pass over
// MOM_IMPLEMENTATION_PLAN_v2.md §38.5's six hook invariants, from the Codex
// side. It mirrors internal/hooks/claude/acceptance_test.go's rationale —
// see that file's package doc comment for the full explanation of why each
// of these is a genuine gap rather than a duplicate of existing coverage —
// and additionally closes one Codex-specific gap: unlike Claude's
// posttooluse_test.go, Codex's own posttooluse_test.go had no cheapness
// assertion at all for invariant (6) ("PostToolUse does not invoke
// expensive processing").
package codex

import (
	"bytes"
	"context"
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
	"mom/internal/project"
)

// startCountingDaemon is internal/hooks/claude's helper of the same name,
// duplicated here rather than imported: package codex cannot reach package
// claude's unexported test helpers (and importing internal/hooks/claude
// from here for a test-only helper would be a needless production-adjacent
// dependency) — this mirrors the existing pattern throughout this
// codebase's hook packages (e.g. support.go's hookTimeout/detectBranch/
// writeRecoveryEvent are already deliberate byte-for-byte duplicates
// between the two packages).
// Only a SUCCESSFUL decode (a genuine Request was actually sent, as
// opposed to e.g. waitForSocket's own bare connect-and-close connectivity
// probe, which never writes anything) increments the counter — that probe
// must not be mistaken for a hook's real call.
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
// send (e.g. PostToolUse needs a non-empty event_type, or its own
// nothing-to-journal short-circuit — see TestRunPostToolUse_EmptyEventType_
// IsNoOp — never reaches the daemon at all).
type contactCase struct {
	name  string
	stdin func(cwd string) string
	run   func(stdin string) error
}

func allContactCases() []contactCase {
	return []contactCase{
		{
			name:  "RunSessionStart",
			stdin: func(cwd string) string { return fmt.Sprintf(`{"session_id":"cnt-ss","cwd":%q}`, cwd) },
			run: func(in string) error {
				var o, e bytes.Buffer
				return RunSessionStart(strings.NewReader(in), &o, &e)
			},
		},
		{
			name: "RunUserPromptSubmit",
			stdin: func(cwd string) string {
				return fmt.Sprintf(`{"session_id":"cnt-ups","cwd":%q,"prompt":"narwhal"}`, cwd)
			},
			run: func(in string) error {
				var o, e bytes.Buffer
				return RunUserPromptSubmit(strings.NewReader(in), &o, &e)
			},
		},
		{
			name: "RunPostToolUse",
			stdin: func(cwd string) string {
				return fmt.Sprintf(`{"session_id":"cnt-ptu","cwd":%q,"event_type":"edit","payload":{"files_touched":["a.go"]}}`, cwd)
			},
			run: func(in string) error {
				var o, e bytes.Buffer
				return RunPostToolUse(strings.NewReader(in), &o, &e)
			},
		},
		{
			name:  "RunSessionEnd",
			stdin: func(cwd string) string { return fmt.Sprintf(`{"session_id":"cnt-se","cwd":%q}`, cwd) },
			run: func(in string) error {
				var o, e bytes.Buffer
				return RunSessionEnd(strings.NewReader(in), &o, &e)
			},
		},
	}
}

// TestAllHooks_AlwaysContactDaemon covers invariant (1) — "hook always
// attempts Mom" — for all four Codex hooks, the same way internal/hooks/
// claude's own version does: a wire-level call count via a real counting
// listener, not an inferred effect.
func TestAllHooks_AlwaysContactDaemon(t *testing.T) {
	for _, c := range allContactCases() {
		t.Run(c.name, func(t *testing.T) {
			paths := setHookXDGEnv(t)
			count := startCountingDaemon(t, paths)
			cwd := hookCWD(t)

			if err := c.run(c.stdin(cwd)); err != nil {
				t.Fatalf("%s returned error: %v", c.name, err)
			}
			if got := atomic.LoadInt64(count); got != 1 {
				t.Errorf("%s: daemon received %d request(s), want exactly 1 (hook must always attempt Mom)", c.name, got)
			}
		})
	}
}

// TestRunPostToolUse_IsCheap covers invariant (6) for Codex, mirroring
// internal/hooks/claude/posttooluse_test.go's own TestRunPostToolUse_
// IsCheap (§16.3: "do not invoke an LLM after every tool use"). Codex's
// posttooluse_test.go otherwise covers (a)/(b)/(c)/no-op but had no timing
// assertion at all — this closes that gap using the same generous,
// order-of-magnitude-below-a-real-LLM-call bound and rationale.
func TestRunPostToolUse_IsCheap(t *testing.T) {
	paths := setHookXDGEnv(t)
	startTestDaemon(t, paths)
	cwd := hookCWD(t)

	stdin := fmt.Sprintf(`{"session_id":"ses_cheap","cwd":%q,"event_type":"edit","payload":{"files_touched":["a.go"]}}`, cwd)

	var stdout, stderr bytes.Buffer
	start := time.Now()
	if err := RunPostToolUse(strings.NewReader(stdin), &stdout, &stderr); err != nil {
		t.Fatalf("RunPostToolUse returned error: %v", err)
	}
	elapsed := time.Since(start)

	t.Logf("RunPostToolUse elapsed: %s", elapsed)
	const bound = 2 * time.Second
	if elapsed > bound {
		t.Errorf("RunPostToolUse took %s, want under %s (proxy for 'no expensive processing')", elapsed, bound)
	}
}

// distinctHookCWD is like hookCWD but writes marker into the repo's
// README, guaranteeing two calls within the same test produce distinct git
// root-commit hashes regardless of git's one-second commit-timestamp
// resolution. See internal/hooks/claude's identical helper for the full
// rationale.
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

// TestSessionStart_TwoRepos_ResolveDistinctProjectIDs is Codex's
// counterpart to internal/hooks/claude's own project-isolation test: it
// proves Codex's own hook wiring reaches the same server-side detectScope/
// DetectProjectKeyWithFallback resolution correctly for two distinct real
// git repositories (two distinct, non-empty project ids, inspected
// directly via project.SessionStore). The heavier memory-retrieval
// cross-project-bleed proof lives once, in internal/hooks/claude — the
// resolution mechanism itself is agent-neutral (it never consults
// Request.Agent, only Request.CWD), and parity_test.go separately already
// proves Claude and Codex resolve the SAME project identically — so
// duplicating the full bleed test here would not add coverage of anything
// Codex-specific.
func TestSessionStart_TwoRepos_ResolveDistinctProjectIDs(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)

	repoA := distinctHookCWD(t, "codex-proj-a")
	repoB := distinctHookCWD(t, "codex-proj-b")

	stdinA := strings.NewReader(fmt.Sprintf(`{"session_id":"cx-proj-a","cwd":%q}`, repoA))
	var outA, errA bytes.Buffer
	if err := RunSessionStart(stdinA, &outA, &errA); err != nil {
		t.Fatalf("RunSessionStart(repoA): %v", err)
	}
	stdinB := strings.NewReader(fmt.Sprintf(`{"session_id":"cx-proj-b","cwd":%q}`, repoB))
	var outB, errB bytes.Buffer
	if err := RunSessionStart(stdinB, &outB, &errB); err != nil {
		t.Fatalf("RunSessionStart(repoB): %v", err)
	}

	sessions := project.NewSessionStore(sqlDB)
	sessA, err := sessions.GetSession(context.Background(), "cx-proj-a")
	if err != nil {
		t.Fatalf("GetSession(cx-proj-a): %v", err)
	}
	sessB, err := sessions.GetSession(context.Background(), "cx-proj-b")
	if err != nil {
		t.Fatalf("GetSession(cx-proj-b): %v", err)
	}

	if sessA.ProjectID == "" || sessB.ProjectID == "" {
		t.Fatalf("expected non-empty resolved project ids, got A=%q B=%q", sessA.ProjectID, sessB.ProjectID)
	}
	if sessA.ProjectID == sessB.ProjectID {
		t.Errorf("two distinct git repos resolved to the SAME project id %q — cross-project bleed", sessA.ProjectID)
	}
}
