package daemon

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// isZeroResponse reports whether resp is the zero Response{} value.
// Response embeds slice fields (Memories, Results), which makes the
// struct non-comparable with == /!=, so this checks the fields
// individually instead.
func isZeroResponse(resp Response) bool {
	return resp.Context == "" &&
		len(resp.Memories) == 0 &&
		resp.Tokens == 0 &&
		resp.Revision == 0 &&
		resp.SessionID == "" &&
		resp.MemoryID == "" &&
		len(resp.Results) == 0 &&
		resp.Error == nil
}

// TestTryContext_NoDaemon covers acceptance: with no daemon running (the
// socket path names nothing), TryContext returns ok=false, an empty
// Response, and does so within a bounded margin of the requested
// timeout — quickly (a dial against a nonexistent socket fails fast), but
// this test still asserts an upper bound so a future regression that made
// failure block until the full timeout (or beyond) would be caught.
func TestTryContext_NoDaemon(t *testing.T) {
	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	timeout := 300 * time.Millisecond

	start := time.Now()
	resp, ok := TryContext(context.Background(), socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Prompt:  "narwhal",
	}, timeout)
	elapsed := time.Since(start)

	if ok {
		t.Fatalf("want ok=false with no daemon listening, got ok=true, resp=%+v", resp)
	}
	if !isZeroResponse(resp) {
		t.Fatalf("want zero Response on failure, got %+v", resp)
	}
	if elapsed > timeout+200*time.Millisecond {
		t.Fatalf("TryContext took %s, want within timeout (%s) plus slack", elapsed, timeout)
	}
}

// TestTryContext_RealDaemon covers acceptance: against a real, running
// Serve instance, TryContext returns ok=true and a well-formed Response
// for a real "context" request.
func TestTryContext_RealDaemon(t *testing.T) {
	sqlDB := newTestDB(t)
	seedMemory(t, sqlDB, "D001", "narwhal")
	cfg := testConfig()

	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveErr := make(chan error, 1)
	go func() { serveErr <- Serve(ctx, socketPath, sqlDB, cfg) }()
	waitForSocket(t, socketPath)

	resp, ok := TryContext(context.Background(), socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Prompt:  "narwhal",
	}, 2*time.Second)

	if !ok {
		t.Fatalf("want ok=true against a real daemon, got ok=false")
	}
	if resp.Error != nil {
		t.Fatalf("want no protocol error, got %+v", resp.Error)
	}
	if resp.Context == "" {
		t.Fatalf("want non-empty Context, got empty Response=%+v", resp)
	}

	cancel()
	select {
	case <-serveErr:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancellation")
	}
}

// TestTryContext_DaemonErrorResponseStillOK covers the distinction
// documented on TryContext: a real daemon that responds with a structured
// Response.Error (here, via the unimplemented "event" action) still
// communicated successfully, so TryContext must report ok=true — only
// resp.Error, not ok, should carry that failure.
func TestTryContext_DaemonErrorResponseStillOK(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveErr := make(chan error, 1)
	go func() { serveErr <- Serve(ctx, socketPath, sqlDB, cfg) }()
	waitForSocket(t, socketPath)

	resp, ok := TryContext(context.Background(), socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionEvent,
	}, 2*time.Second)

	if !ok {
		t.Fatalf("want ok=true when the daemon replies with a protocol error, got ok=false")
	}
	// ActionEvent with no event_type is a deterministic protocol error
	// (mom-1ck.4 made "event" a real, implemented action — see
	// dispatch.go's dispatchEvent) rather than the actions probed daemon
	// aliveness against being unimplemented; either way, what this test
	// cares about is that TryContext reports ok=true for a reached daemon
	// that replied with a structured error.
	if resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("want an invalid_request protocol error, got %+v", resp)
	}

	cancel()
	select {
	case <-serveErr:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancellation")
	}
}

// hungListener starts a bare Unix listener at socketPath that accepts
// connections and then does nothing at all — never reads, never writes,
// never closes — simulating a daemon process that is alive (the socket
// exists and accepts) but wedged (e.g. deadlocked) before it can produce
// a response. It is torn down via t.Cleanup.
func hungListener(t *testing.T, socketPath string) {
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
			// Deliberately never read or write; hold the connection open
			// until the listener (and thus the connection) is closed by
			// t.Cleanup.
			t.Cleanup(func() { conn.Close() })
		}
	}()
}

// TestTryContext_HungDaemon covers the critical acceptance case: a daemon
// that accepts the connection but never responds must not make
// TryContext block past its timeout. A short timeout is used and wall
// clock elapsed is asserted to stay close to it (with slack for test
// environment jitter), never anywhere near unbounded.
func TestTryContext_HungDaemon(t *testing.T) {
	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	hungListener(t, socketPath)

	timeout := 300 * time.Millisecond
	start := time.Now()
	resp, ok := TryContext(context.Background(), socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Prompt:  "narwhal",
	}, timeout)
	elapsed := time.Since(start)

	if ok {
		t.Fatalf("want ok=false against a hung daemon, got ok=true, resp=%+v", resp)
	}
	if !isZeroResponse(resp) {
		t.Fatalf("want zero Response on failure, got %+v", resp)
	}
	// Generous slack for scheduler/CI jitter, but this must never approach
	// "blocked indefinitely" — a regression here would show up as a test
	// timeout, not just a slow assertion failure.
	if elapsed < timeout || elapsed > timeout+1*time.Second {
		t.Fatalf("TryContext against a hung daemon took %s, want close to timeout %s", elapsed, timeout)
	}
}

// malformedResponseListener starts a bare Unix listener that accepts one
// connection, discards whatever the client sends, writes a truncated/
// malformed JSON blob back, and closes.
func malformedResponseListener(t *testing.T, socketPath string) {
	t.Helper()
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen %s: %v", socketPath, err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 4096)
		_, _ = conn.Read(buf) // discard whatever the client wrote
		_, _ = conn.Write([]byte(`{"context": "truncated garbage that is not valid json`))
	}()
}

// TestTryContext_MalformedResponse covers acceptance: a response that
// isn't well-formed JSON must not panic or hang TryContext — it must
// return ok=false like any other connectivity-shaped failure.
func TestTryContext_MalformedResponse(t *testing.T) {
	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	malformedResponseListener(t, socketPath)

	timeout := 2 * time.Second
	start := time.Now()
	resp, ok := TryContext(context.Background(), socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Prompt:  "narwhal",
	}, timeout)
	elapsed := time.Since(start)

	if ok {
		t.Fatalf("want ok=false for a malformed response, got ok=true, resp=%+v", resp)
	}
	if !isZeroResponse(resp) {
		t.Fatalf("want zero Response on failure, got %+v", resp)
	}
	if elapsed > timeout {
		t.Fatalf("TryContext took %s, want well within timeout %s for a fast malformed reply", elapsed, timeout)
	}
}

// crashingListener starts a bare Unix listener that accepts one
// connection, reads whatever the client sends, then closes the
// connection immediately without writing anything back — simulating a
// daemon process that dies mid-request (as opposed to hanging, which
// TestTryContext_HungDaemon covers, or replying with garbage, which
// TestTryContext_MalformedResponse covers).
func crashingListener(t *testing.T, socketPath string) {
	t.Helper()
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen %s: %v", socketPath, err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 4096)
		_, _ = conn.Read(buf) // discard whatever the client wrote
		conn.Close()          // die without ever writing a response
	}()
}

// TestTryContext_DaemonCrashMidRequest covers acceptance: a daemon that
// accepts a connection, reads the request, then dies (closes the
// connection) before writing any response must look like any other
// connectivity failure to the caller — ok=false, a zero Response — and
// must fail fast (an abrupt close is a read error, not a timeout), unlike
// TestTryContext_HungDaemon which blocks until the timeout elapses.
func TestTryContext_DaemonCrashMidRequest(t *testing.T) {
	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	crashingListener(t, socketPath)

	timeout := 2 * time.Second
	start := time.Now()
	resp, ok := TryContext(context.Background(), socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Prompt:  "narwhal",
	}, timeout)
	elapsed := time.Since(start)

	if ok {
		t.Fatalf("want ok=false when the daemon crashes mid-request, got ok=true, resp=%+v", resp)
	}
	if !isZeroResponse(resp) {
		t.Fatalf("want zero Response on failure, got %+v", resp)
	}
	if elapsed > timeout {
		t.Fatalf("TryContext took %s, want well within timeout %s for an abrupt close", elapsed, timeout)
	}
}
