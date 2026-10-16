// failure_policy_test.go is the core deliverable for bd task mom-1ck.7
// (Hook Failure Policy, MOM_IMPLEMENTATION_PLAN_v2.md §17/§18): it proves,
// end to end and against BOTH internal/hooks/claude and
// internal/hooks/codex, that "hook must execute" and "Mom must succeed" are
// genuinely decoupled.
//
// It lives in this external codex_test package (alongside parity_test.go,
// reusing its unexported test helpers — setHookXDGEnv, newMigratedDB,
// waitForSocket, looseConfig, startTestDaemon, sharedRepo — since they are
// all defined in this same package) specifically so it can drive both
// production packages side by side without an import cycle (neither
// package imports the other).
//
// Two scenarios:
//
//   - TestKillDaemonMidSession_AllHooksFailOpenWithRecoveryEvent: start a
//     real daemon, prove one hook call succeeds cleanly against it (no
//     recovery event), kill the daemon mid-"session", then run every one of
//     the 10 hook functions across both packages (6 Claude + 4 Codex)
//     against the now-dead daemon and assert each: returns a nil error,
//     produces exactly one recovery-journal file, and does so quickly (no
//     hang). The recovery files are then confirmed importable via
//     internal/recovery.Import.
//   - TestHungDaemon_RepresentativeHooksFailOpenWithinTimeout: a bare
//     listener that accepts but never responds (simulating a wedged, not
//     merely absent, daemon — the practical shape a "DB locked"/overloaded
//     daemon takes from a hook's perspective, since
//     internal/db.SetMaxOpenConns(1) makes a real SQLITE_BUSY unreachable
//     at the daemon's own connection). One representative hook per package
//     is run against it and must still return nil within a bounded time.
package codex_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"mom/internal/config"
	"mom/internal/daemon"
	"mom/internal/hooks/claude"
	"mom/internal/hooks/codex"
	"mom/internal/recovery"
)

// startKillableDaemon is like startTestDaemon (parity_test.go) but hands
// back an explicit kill func instead of only registering t.Cleanup, so a
// test can kill the daemon mid-test and keep running hooks against the now
// -dead socket afterward. It still registers the same kill logic via
// t.Cleanup as a safety net in case the test never calls kill itself.
func startKillableDaemon(t *testing.T, paths config.Paths) (kill func()) {
	t.Helper()

	sqlDB := newMigratedDB(t)
	cfg := looseConfig()

	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() { serveErr <- daemon.Serve(ctx, paths.SocketPath, sqlDB, cfg) }()
	waitForSocket(t, paths.SocketPath)

	done := false
	kill = func() {
		t.Helper()
		if done {
			return
		}
		done = true
		cancel()
		select {
		case <-serveErr:
		case <-time.After(5 * time.Second):
			t.Fatal("daemon.Serve did not return within 5s of being killed")
		}
	}
	t.Cleanup(kill)
	return kill
}

// hungHookListener starts a bare Unix listener at socketPath that accepts
// connections and then never reads, writes, or closes them — a daemon that
// is technically "up" (the socket exists and accepts) but wedged before it
// can ever produce a response. Mirrors internal/daemon/client_test.go's own
// hungListener helper (unexported there, so duplicated here rather than
// imported).
func hungHookListener(t *testing.T, socketPath string) {
	t.Helper()
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen %s: %v", socketPath, err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { conn.Close() })
		}
	}()
}

// hookCall names one (agent, hook) pair this test drives, plus the stdin
// payload to feed it. Each payload is deliberately shaped to guarantee the
// hook makes a daemon call on this invocation (e.g. PostToolUse needs a
// recognized tool/event so its own classification does not short-circuit
// before ever reaching the daemon) so that, once the daemon is dead, every
// single one of these is guaranteed to hit the §17 fail-open path and write
// a §18 recovery event.
type hookCall struct {
	name  string
	run   func(stdin string) error
	stdin string
}

// allHookCalls returns one entry per hook function that exists across both
// internal/hooks/claude (6) and internal/hooks/codex (4) — 10 total,
// matching mom-1ck.7's acceptance criteria scope — each wired to run
// against repo as cwd and session as session_id.
func allHookCalls(repo, session string) []hookCall {
	return []hookCall{
		{
			name:  "claude.RunSessionStart",
			stdin: fmt.Sprintf(`{"session_id":%q,"cwd":%q}`, session+"-css", repo),
			run: func(in string) error {
				var out, errw bytes.Buffer
				return claude.RunSessionStart(strings.NewReader(in), &out, &errw)
			},
		},
		{
			name:  "claude.RunUserPromptSubmit",
			stdin: fmt.Sprintf(`{"session_id":%q,"cwd":%q,"prompt":"narwhal"}`, session+"-cup", repo),
			run: func(in string) error {
				var out, errw bytes.Buffer
				return claude.RunUserPromptSubmit(strings.NewReader(in), &out, &errw)
			},
		},
		{
			name: "claude.RunPostToolUse",
			stdin: fmt.Sprintf(
				`{"session_id":%q,"cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"a.go"}}`,
				session+"-cpt", repo,
			),
			run: func(in string) error {
				var out, errw bytes.Buffer
				return claude.RunPostToolUse(strings.NewReader(in), &out, &errw)
			},
		},
		{
			name:  "claude.RunStop",
			stdin: fmt.Sprintf(`{"session_id":%q,"cwd":%q,"files_touched":["a.go"],"test_state":"passed"}`, session+"-cst", repo),
			run: func(in string) error {
				var out, errw bytes.Buffer
				return claude.RunStop(strings.NewReader(in), &out, &errw)
			},
		},
		{
			name:  "claude.RunSessionEnd",
			stdin: fmt.Sprintf(`{"session_id":%q,"cwd":%q}`, session+"-cse", repo),
			run: func(in string) error {
				var out, errw bytes.Buffer
				return claude.RunSessionEnd(strings.NewReader(in), &out, &errw)
			},
		},
		{
			name:  "claude.RunPreCompact",
			stdin: fmt.Sprintf(`{"session_id":%q,"cwd":%q}`, session+"-cpc", repo),
			run: func(in string) error {
				var out, errw bytes.Buffer
				return claude.RunPreCompact(strings.NewReader(in), &out, &errw)
			},
		},
		{
			name:  "codex.RunSessionStart",
			stdin: fmt.Sprintf(`{"session_id":%q,"cwd":%q}`, session+"-xss", repo),
			run: func(in string) error {
				var out, errw bytes.Buffer
				return codex.RunSessionStart(strings.NewReader(in), &out, &errw)
			},
		},
		{
			name:  "codex.RunUserPromptSubmit",
			stdin: fmt.Sprintf(`{"session_id":%q,"cwd":%q,"prompt":"narwhal"}`, session+"-xup", repo),
			run: func(in string) error {
				var out, errw bytes.Buffer
				return codex.RunUserPromptSubmit(strings.NewReader(in), &out, &errw)
			},
		},
		{
			name: "codex.RunPostToolUse",
			stdin: fmt.Sprintf(
				`{"session_id":%q,"cwd":%q,"event_type":"edit","payload":{"files_touched":["a.go"]}}`,
				session+"-xpt", repo,
			),
			run: func(in string) error {
				var out, errw bytes.Buffer
				return codex.RunPostToolUse(strings.NewReader(in), &out, &errw)
			},
		},
		{
			name:  "codex.RunSessionEnd",
			stdin: fmt.Sprintf(`{"session_id":%q,"cwd":%q}`, session+"-xse", repo),
			run: func(in string) error {
				var out, errw bytes.Buffer
				return codex.RunSessionEnd(strings.NewReader(in), &out, &errw)
			},
		},
	}
}

// TestKillDaemonMidSession_AllHooksFailOpenWithRecoveryEvent is the core
// deliverable for mom-1ck.7: killing the daemon mid-session must leave both
// Claude and Codex fully usable (every hook still returns nil, promptly)
// and every resulting failure path must record a §18 recovery event.
func TestKillDaemonMidSession_AllHooksFailOpenWithRecoveryEvent(t *testing.T) {
	paths := setHookXDGEnv(t)
	kill := startKillableDaemon(t, paths)
	repo := sharedRepo(t)

	// Phase 1: prove normal operation against a healthy daemon first — a
	// well-formed call succeeds with no recovery event, establishing the
	// baseline this test's "kill mid-session" claim actually contrasts
	// against.
	preKillStdin := fmt.Sprintf(`{"session_id":"pre-kill","cwd":%q}`, repo)
	var out, errw bytes.Buffer
	if err := claude.RunSessionStart(strings.NewReader(preKillStdin), &out, &errw); err != nil {
		t.Fatalf("pre-kill claude.RunSessionStart returned error: %v", err)
	}
	if got := recoveryFileCountAt(t, paths.RecoveryDir); got != 0 {
		t.Fatalf("recovery file count after a healthy call = %d, want 0", got)
	}

	// Kill the daemon mid-session.
	kill()

	// Phase 2: every hook across both packages must still fail open.
	calls := allHookCalls(repo, "kill-mid-session")
	const perCallBound = 3 * time.Second // hookTimeout (2s in both packages) plus generous slack
	start := time.Now()
	for _, c := range calls {
		callStart := time.Now()
		err := c.run(c.stdin)
		elapsed := time.Since(callStart)

		if err != nil {
			t.Errorf("%s returned error against a dead daemon: %v", c.name, err)
		}
		if elapsed > perCallBound {
			t.Errorf("%s took %s against a dead daemon, want within %s (no hang)", c.name, elapsed, perCallBound)
		}
	}
	totalElapsed := time.Since(start)
	t.Logf("ran %d hooks against a killed daemon in %s", len(calls), totalElapsed)

	if got, want := recoveryFileCountAt(t, paths.RecoveryDir), len(calls); got != want {
		t.Fatalf("recovery file count after killing the daemon = %d, want %d (one per hook call)", got, want)
	}

	// Confirm the recovery files are well-formed and importable per §18,
	// not just present on disk.
	sqlDB := newMigratedDB(t)
	imported, err := recovery.Import(context.Background(), sqlDB, paths.RecoveryDir)
	if err != nil {
		t.Fatalf("recovery.Import: %v", err)
	}
	if imported != len(calls) {
		t.Errorf("recovery.Import imported = %d, want %d", imported, len(calls))
	}
	if got := recoveryFileCountAt(t, paths.RecoveryDir); got != 0 {
		t.Errorf("recovery dir still has %d file(s) after Import, want 0", got)
	}
}

// TestHungDaemon_RepresentativeHooksFailOpenWithinTimeout covers the
// "daemon technically up but wedged/overloaded" case distinct from "no
// daemon at all": a bare listener accepts the connection and then never
// responds. This is also the realistic shape of §17's "DB locked" failure
// mode from a hook's perspective (internal/db.SetMaxOpenConns(1) makes a
// real SQLITE_BUSY unreachable at the daemon's own connection per
// mom-7gy.6, so the practical analogue is the daemon itself being slow/
// blocked such that a hook's TryContext call times out waiting for a
// response — the same externally observable behavior as a hung daemon).
func TestHungDaemon_RepresentativeHooksFailOpenWithinTimeout(t *testing.T) {
	paths := setHookXDGEnv(t)
	hungHookListener(t, paths.SocketPath)
	repo := sharedRepo(t)

	const timeoutBound = 4 * time.Second // hookTimeout (2s) plus generous CI slack

	t.Run("claude", func(t *testing.T) {
		stdin := fmt.Sprintf(`{"session_id":"hung-claude","cwd":%q,"prompt":"narwhal"}`, repo)
		var out, errw bytes.Buffer

		start := time.Now()
		err := claude.RunUserPromptSubmit(strings.NewReader(stdin), &out, &errw)
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("claude.RunUserPromptSubmit returned error against a hung daemon: %v", err)
		}
		if elapsed > timeoutBound {
			t.Fatalf("claude.RunUserPromptSubmit took %s against a hung daemon, want within %s", elapsed, timeoutBound)
		}
		if out.Len() != 0 {
			t.Errorf("claude.RunUserPromptSubmit wrote stdout against a hung daemon: %q", out.String())
		}
	})

	t.Run("codex", func(t *testing.T) {
		stdin := fmt.Sprintf(`{"session_id":"hung-codex","cwd":%q,"prompt":"narwhal"}`, repo)
		var out, errw bytes.Buffer

		start := time.Now()
		err := codex.RunUserPromptSubmit(strings.NewReader(stdin), &out, &errw)
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("codex.RunUserPromptSubmit returned error against a hung daemon: %v", err)
		}
		if elapsed > timeoutBound {
			t.Fatalf("codex.RunUserPromptSubmit took %s against a hung daemon, want within %s", elapsed, timeoutBound)
		}
		// Unlike Claude's hook, Codex's must still write a valid,
		// non-empty JSON envelope even on this fail-open path — see
		// internal/hooks/codex/userpromptsubmit.go's package doc comment.
		var decoded struct {
			HookSpecificOutput struct {
				HookEventName     string `json:"hookEventName"`
				AdditionalContext string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
			t.Fatalf("codex.RunUserPromptSubmit stdout against a hung daemon is not valid JSON: %v\nstdout: %q", err, out.String())
		}
		if decoded.HookSpecificOutput.AdditionalContext != "" {
			t.Errorf("codex.RunUserPromptSubmit additionalContext against a hung daemon = %q, want empty", decoded.HookSpecificOutput.AdditionalContext)
		}
	})

	if got, want := recoveryFileCountAt(t, paths.RecoveryDir), 2; got != want {
		t.Errorf("recovery file count after two hung-daemon calls = %d, want %d", got, want)
	}
}

// recoveryFileCountAt counts "*.jsonl" recovery files currently written
// under dir. Named distinctly from internal/hooks/claude's own
// (unexported, package-scoped) recoveryFileCount helper since this external
// test package cannot reach it.
func recoveryFileCountAt(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read recovery dir %s: %v", dir, err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			n++
		}
	}
	return n
}
