// server.go implements the daemon's socket lifecycle (mom-7gy.2): binding
// the Unix domain socket, detecting and reclaiming a stale socket left
// behind by a crashed daemon, refusing to start a second daemon against a
// socket that already has a live listener, one-connection-per-request
// handling, and graceful shutdown on context cancellation. It also
// provides PID file management (AcquirePIDFile) for "mom daemon" (see
// daemon.go) to refuse starting a second instance even before it gets as
// far as the socket.
package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"mom/internal/config"
)

// probeDialTimeout bounds how long Serve waits when probing an existing
// socket file to tell a stale one (nothing listening) from a live one
// (another daemon already bound).
const probeDialTimeout = 200 * time.Millisecond

// drainTimeout bounds how long Serve waits, once its context is canceled,
// for in-flight connections to finish before it closes the listener and
// returns regardless. Connections are one-request-per-connection and
// short-lived (hook invocations make one call and exit), so in practice
// this is a safety margin, not an expected wait.
const drainTimeout = 5 * time.Second

// connDeadline bounds how long a single connection's request read and
// response write may each take, so a slow or hostile client cannot pin a
// server goroutine open forever.
const connDeadline = 10 * time.Second

// Serve listens on the Unix domain socket at socketPath and serves the
// daemon protocol (Request/Response, see protocol.go and Dispatch) until
// ctx is canceled, then shuts down cleanly: it stops accepting new
// connections, waits (up to drainTimeout) for in-flight ones to finish,
// closes the listener, removes the socket file, and returns nil.
//
// Framing: one JSON-encoded Request per connection, one JSON-encoded
// Response written back, then the connection is closed
// (one-request-per-connection — hooks are short-lived CLI invocations that
// make exactly one call, so this is the simplest framing that is also
// sufficient). Request/Response are each a single JSON object;
// encoding/json's Decoder/Encoder read and write exactly one JSON value
// each, so no explicit length prefix or delimiter is needed beyond that.
//
// Stale socket handling: if a file already exists at socketPath, Serve
// first dials it (net.DialTimeout, probeDialTimeout). A successful dial
// means another daemon is already listening there, so Serve returns an
// error rather than silently taking over the socket. A failed dial means
// the file is a stale leftover from a daemon that did not clean up after
// itself (e.g. it was killed) — Serve removes it and proceeds to bind.
func Serve(ctx context.Context, socketPath string, db *sql.DB, cfg *config.Config) error {
	if err := reclaimStaleSocket(socketPath); err != nil {
		return err
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("daemon: listen on %s: %w", socketPath, err)
	}

	shuttingDown := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(shuttingDown)
		_ = ln.Close()
	}()

	var wg sync.WaitGroup
acceptLoop:
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-shuttingDown:
				break acceptLoop
			default:
			}
			if ctx.Err() != nil {
				break acceptLoop
			}
			// Unexpected, non-shutdown accept error (e.g. a transient
			// resource limit): skip it and keep serving rather than
			// tearing down the whole daemon over one bad Accept call.
			continue
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			handleConn(ctx, conn, db, cfg)
		}()
	}

	waitDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(drainTimeout):
	}

	_ = os.Remove(socketPath)
	return nil
}

// reclaimStaleSocket checks socketPath before Serve binds it: a missing
// file is fine (nothing to do), a file with a live listener behind it is a
// hard error (another daemon owns it), and a file with nothing listening
// behind it is stale and removed so Serve's own net.Listen can succeed.
func reclaimStaleSocket(socketPath string) error {
	if _, err := os.Stat(socketPath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("daemon: stat socket %s: %w", socketPath, err)
	}

	conn, err := net.DialTimeout("unix", socketPath, probeDialTimeout)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("daemon: another instance is already listening on %s", socketPath)
	}

	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("daemon: remove stale socket %s: %w", socketPath, err)
	}
	return nil
}

// handleConn serves exactly one request over conn: decode one Request,
// dispatch it, encode and write back one Response, then close. Any
// decode failure (malformed JSON, wrong shape, ...) is answered with an
// invalid_request ProtocolError rather than dropping the connection
// silently, except a client that connects and disconnects without sending
// anything at all (io.EOF before any bytes), which has nothing to respond
// to.
func handleConn(ctx context.Context, conn net.Conn, db *sql.DB, cfg *config.Config) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(connDeadline))

	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		if errors.Is(err, io.EOF) {
			return
		}
		writeResponse(conn, NewErrorResponse(ErrCodeInvalidRequest, fmt.Sprintf("malformed request: %v", err)))
		return
	}

	if err := writeResponse(conn, Dispatch(ctx, db, cfg, req)); err != nil {
		// The client gave up waiting and never saw the context, so it must
		// not be treated as already delivered.
		injections.forget(sessionKey{db, req.Session})
	}
}

// writeResponse encodes resp as JSON and writes it to conn. A Response
// contains no channels, functions, or cyclic structures, so json.Marshal
// on it should never actually fail; the fallback below is defensive rather
// than expected to trigger.
func writeResponse(conn net.Conn, resp Response) error {
	data, err := json.Marshal(resp)
	if err != nil {
		data, _ = json.Marshal(NewErrorResponse(ErrCodeInternal, "failed to encode response"))
	}
	data = append(data, '\n')
	_, err = conn.Write(data)
	return err
}

// AcquirePIDFile claims pidPath for the current process, per §19's
// requirement that "mom daemon" refuse to start a second instance:
//
//   - if pidPath names a process that is still alive, it returns an error
//     rather than starting a second daemon;
//   - if pidPath is missing, unreadable as a pid, or names a process that
//     is no longer alive (a stale pidfile from a daemon that crashed
//     without cleaning up), any existing file is removed and the current
//     process's pid is written in its place.
//
// On success, the returned release func removes pidPath; callers should
// invoke it on clean shutdown (e.g. via defer).
func AcquirePIDFile(pidPath string) (release func(), err error) {
	pid, alive, err := readAlivePID(pidPath)
	if err != nil {
		return nil, err
	}
	if alive {
		return nil, fmt.Errorf("daemon: already running (pid %d, pidfile %s)", pid, pidPath)
	}

	if err := os.Remove(pidPath); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("daemon: remove stale pidfile %s: %w", pidPath, err)
	}
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		return nil, fmt.Errorf("daemon: write pidfile %s: %w", pidPath, err)
	}

	return func() { _ = os.Remove(pidPath) }, nil
}

// StopDaemon signals a running daemon (identified by pidPath) to shut
// down via SIGTERM and waits up to 3s for its process to exit. A missing
// or stale pidfile (no daemon running) is not an error — there is simply
// nothing to stop.
func StopDaemon(pidPath string) error {
	pid, alive, err := readAlivePID(pidPath)
	if err != nil {
		return err
	}
	if !alive {
		return nil
	}

	if err := TerminateProcess(pid); err != nil {
		return fmt.Errorf("daemon: signal pid %d: %w", pid, err)
	}

	const shutdownBudget = 3 * time.Second
	deadline := time.Now().Add(shutdownBudget)
	for time.Now().Before(deadline) {
		if !ProcessAlive(pid) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("daemon: pid %d did not exit within %s", pid, shutdownBudget)
}

// readAlivePID reads and parses pidPath, reporting whether it names a
// process that is currently alive. A missing file, unparsable contents, or
// a non-positive pid are all treated as "not alive" (nothing to conflict
// with) rather than errors — only a genuine I/O failure reading an
// existing file is returned as err.
func readAlivePID(pidPath string) (pid int, alive bool, err error) {
	data, err := os.ReadFile(pidPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("daemon: read pidfile %s: %w", pidPath, err)
	}

	pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
	if convErr != nil || pid <= 0 {
		return 0, false, nil
	}
	return pid, ProcessAlive(pid), nil
}
