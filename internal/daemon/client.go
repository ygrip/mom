// client.go implements the daemon client used by hooks and the CLI
// (mom-7gy.3): a thin, fail-open Unix-socket client bounded by a single
// overall timeout.
//
// §17 (Hook Failure Policy) draws the line this file enforces in code:
// "hook must execute" is a hard requirement, "Mom must succeed" is not.
// Mom must never make Claude/Codex unusable because the daemon crashed,
// hung, or was never started. Concretely: no daemon, a daemon that never
// answers, or a daemon that answers with garbage must all look the same
// to a caller — an empty Response and a signal to fall back — never a Go
// error that a naive caller might treat as fatal, and never a block that
// outlasts the caller's timeout budget.
//
// Two layers:
//
//   - Call is the low-level primitive: it dials socketPath, writes req
//     using exactly the framing Serve expects (one JSON-encoded Request,
//     newline not required on the wire since json.Decoder reads exactly
//     one JSON value, but Encode's trailing newline is harmless and
//     matches Serve's own writeResponse framing), and decodes exactly one
//     JSON Response back. It returns a Go error for any failure — dial,
//     write, read, or decode — because a lower-level primitive should not
//     hide failure from a caller that wants to distinguish them.
//   - TryContext is the public entrypoint hooks and CLI code should
//     actually call. It wraps Call and converts every connectivity-shaped
//     failure into ok=false with a zero Response, per §18's recovery
//     journal: ok=false is exactly the signal a caller should branch on
//     to decide "the daemon didn't help, fall back to recovery
//     journaling and/or proceed with no context."
//
// ok=true vs ok=false is a connectivity distinction, not a success
// distinction: a Response carrying a structured Response.Error (e.g. an
// unimplemented action, or a malformed request the daemon rejected) still
// means the daemon was reached and replied, so TryContext reports
// ok=true. ok=false means the daemon could not be reached or did not
// reply intelligibly at all — dial failure, timeout, or an unparsable
// response — which is a materially different failure a caller cannot
// route around by fixing its own request.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"
)

// dialFraction is the share of the overall timeout reserved for dialing
// the socket. The remainder is left for writing the request and reading
// the response, so a slow-to-accept socket cannot by itself consume the
// whole budget and starve the read side. It also acts as a hard cap
// (dialFraction of a very large timeout is still bounded) is not needed
// here since dial time is naturally small for a local Unix socket; this
// split only matters for keeping the overall deadline honest under a
// short timeout.
const dialFraction = 0.5

// Call connects to the Unix domain socket at socketPath, sends req using
// the same one-request-per-connection framing Serve (server.go) expects,
// and returns the decoded Response. The whole operation — dial, write,
// and read — is bounded so it never takes longer than timeout, regardless
// of ctx's own deadline (the shorter of the two effectively applies,
// since both a context deadline and conn.SetDeadline are honored).
//
// Call returns a non-nil error for any failure: the socket does not
// exist, the connection is refused, the dial times out, the write fails,
// the read times out, or the response bytes are not a well-formed
// Response. Callers that want fail-open behavior (hooks, CLI) should use
// TryContext instead; Call is exported for callers that need to observe
// and handle these failures explicitly (e.g. tests, or future recovery
// journal logic that wants the underlying error for diagnostics).
func Call(ctx context.Context, socketPath string, req Request, timeout time.Duration) (Response, error) {
	if timeout <= 0 {
		return Response{}, fmt.Errorf("daemon: client timeout must be positive, got %s", timeout)
	}

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	dialTimeout := time.Duration(float64(timeout) * dialFraction)
	if remaining := time.Until(deadline); dialTimeout > remaining {
		dialTimeout = remaining
	}

	dialer := net.Dialer{Deadline: time.Now().Add(dialTimeout)}
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return Response{}, fmt.Errorf("daemon: dial %s: %w", socketPath, err)
	}
	defer conn.Close()

	// One deadline covers the rest of the exchange (write request, read
	// response), so a daemon that accepts the connection but never
	// writes back cannot block past the overall timeout.
	if err := conn.SetDeadline(deadline); err != nil {
		return Response{}, fmt.Errorf("daemon: set deadline: %w", err)
	}

	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Response{}, fmt.Errorf("daemon: write request: %w", err)
	}

	// Serve's framing writes exactly one JSON Response per connection and
	// never sends a second one, so signal end-of-request to the server by
	// closing our write side (matching server_test.go's own client
	// helper pattern) is unnecessary: encoding/json's Decoder reads
	// exactly one JSON value and stops, it does not need EOF to know the
	// object is complete.
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return Response{}, fmt.Errorf("daemon: read response: %w", err)
	}

	return resp, nil
}

// TryContext is the fail-open entrypoint hooks and CLI code should call.
// It never returns a Go error: any connectivity-shaped failure — no
// daemon listening at socketPath, connection refused, a dial or
// read/write timeout, or a malformed/truncated response — yields
// ok=false and a zero Response, within timeout of being called.
//
// ok=true means the daemon was reached and replied with a well-formed
// Response, even if that Response carries a structured Response.Error
// (e.g. ErrCodeNotImplemented or ErrCodeInvalidRequest) — a protocol-level
// error is the daemon successfully communicating that it could not
// fulfill the request, which is categorically different from not being
// reachable at all. Callers that care about that distinction should
// inspect resp.Error themselves after checking ok.
//
// ok=false is the exact condition callers should use to decide whether to
// fall back to recovery journaling (§18: writing a minimal event to
// ~/.local/share/mom/recovery/*.jsonl) and/or proceed with an empty
// context, per §17's fail-open policy. This function does not write that
// journal itself (mom-7gy.7); it only guarantees ok's contract is exactly
// what such a caller needs to branch on.
func TryContext(ctx context.Context, socketPath string, req Request, timeout time.Duration) (resp Response, ok bool) {
	resp, err := Call(ctx, socketPath, req, timeout)
	if err != nil {
		return Response{}, false
	}
	return resp, true
}
