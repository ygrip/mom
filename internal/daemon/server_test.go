package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mom/internal/config"
	"mom/internal/db"
	"mom/internal/memory"
)

// shortSocketDir returns a freshly created temp directory suitable for a
// Unix domain socket path. It deliberately does NOT use t.TempDir(), whose
// path embeds the full (sometimes long) test name — AF_UNIX socket paths
// are capped at sizeof(sockaddr_un.sun_path), 104 bytes on macOS/BSD and
// 108 on Linux, which a long test name plus "/mom.sock" can exceed. A
// short, fixed prefix under os.TempDir() stays comfortably under that
// limit regardless of the calling test's name.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mom-sock-")
	if err != nil {
		t.Fatalf("create socket temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// newTestDB opens and migrates a fresh sqlite database under t.TempDir(),
// mirroring internal/retrieval's own test helper of the same name/shape.
func newTestDB(t *testing.T) *sql.DB {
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

// seedMemory creates a verified, globally-scoped memory whose title and
// summary both repeat term, so a "context"/"search" query for term reliably
// clears the default minimum relevance score.
func seedMemory(t *testing.T, sqlDB *sql.DB, id, term string) {
	t.Helper()
	store := memory.NewStore(sqlDB)
	m := &memory.Memory{
		ID:      id,
		Type:    memory.TypeDecision,
		Status:  memory.StatusVerified,
		Title:   term + " " + term,
		Summary: term + " " + term + " summary",
	}
	if err := store.Create(context.Background(), m); err != nil {
		t.Fatalf("seed memory %q: %v", id, err)
	}
}

// testConfig returns a config whose context-assembly thresholds are loose
// enough that a single, lightly-repeated seeded memory (see seedMemory)
// reliably clears MinimumScore and survives Render's token budget, so
// these tests aren't coupled to the exact composite-score formula.
func testConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Context.MinimumScore = 0
	cfg.Context.MaxMemories = 10
	cfg.Context.TargetTokens = 1000
	cfg.Context.MaxTokens = 2000
	return &cfg
}

// dialAndCall opens a connection to socketPath, sends req as one
// newline-terminated JSON object (Serve's documented framing), and decodes
// exactly one Response back.
func dialAndCall(t *testing.T, socketPath string, req Request) Response {
	t.Helper()

	conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", socketPath, err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	enc := json.NewEncoder(conn)
	if err := enc.Encode(req); err != nil {
		t.Fatalf("encode request: %v", err)
	}

	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp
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

// TestServe_StartServeShutdown covers acceptance (a): Serve starts,
// answers a real "context" request over a real net.Dial client, and shuts
// down cleanly (goroutine returns, socket file removed) once its context
// is canceled.
func TestServe_StartServeShutdown(t *testing.T) {
	sqlDB := newTestDB(t)
	seedMemory(t, sqlDB, "D001", "narwhal")
	cfg := testConfig()

	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // safety net: unblocks Serve's goroutine even if a t.Fatalf below skips the explicit cancel/wait at the end of this test.

	serveErr := make(chan error, 1)
	go func() { serveErr <- Serve(ctx, socketPath, sqlDB, cfg) }()

	waitForSocket(t, socketPath)

	resp := dialAndCall(t, socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Prompt:  "narwhal",
	})
	if resp.Error != nil {
		t.Fatalf("context request returned error: %+v", resp.Error)
	}
	if resp.Context == "" {
		t.Fatalf("context request: want non-empty Context, got empty")
	}
	found := false
	for _, id := range resp.Memories {
		if id == "D001" {
			found = true
		}
	}
	if !found {
		t.Fatalf("context request: want D001 in Memories, got %+v", resp.Memories)
	}

	cancel()

	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("Serve returned error after shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return within 5s of context cancellation")
	}

	if _, err := os.Stat(socketPath); !os.IsNotExist(err) {
		t.Fatalf("socket file %s still exists after shutdown (stat err: %v)", socketPath, err)
	}
}

// TestServe_ReclaimsStaleSocket covers acceptance (b): a socket file left
// behind with nothing listening behind it — simulated here, per this
// task's own suggested alternative, by writing plain garbage bytes to
// socketPath rather than a real socket (net.Listen followed by Close
// unlinks the socket file itself, so it can't be used to leave behind a
// stale *file* the way a killed daemon actually would) — is reclaimed
// rather than treated as a conflict.
func TestServe_ReclaimsStaleSocket(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	if err := os.WriteFile(socketPath, []byte("not a socket"), 0o600); err != nil {
		t.Fatalf("write stale socket file: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveErr := make(chan error, 1)
	go func() { serveErr <- Serve(ctx, socketPath, sqlDB, cfg) }()

	waitForSocket(t, socketPath)

	resp := dialAndCall(t, socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionEvent,
	})
	// ActionEvent with no event_type is now a deterministic invalid_request
	// (mom-1ck.4 made "event" a real action — see dispatch.go's
	// dispatchEvent); this probe only cares that the reclaimed daemon is
	// alive and answering with a structured error.
	if resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("want an invalid_request error from the reclaimed daemon, got %+v", resp)
	}

	cancel()
	select {
	case <-serveErr:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancellation")
	}
}

// TestServe_SecondInstanceRefusesToBind covers acceptance (c): a second
// Serve call against the same socket path, while the first is still
// running, must fail loudly rather than silently succeeding or corrupting
// the first daemon's listener.
func TestServe_SecondInstanceRefusesToBind(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()

	serveErrA := make(chan error, 1)
	go func() { serveErrA <- Serve(ctxA, socketPath, sqlDB, cfg) }()
	waitForSocket(t, socketPath)

	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	err := Serve(ctxB, socketPath, sqlDB, cfg)
	if err == nil {
		t.Fatal("second Serve against the same socket path unexpectedly succeeded")
	}

	// The first daemon must still be alive and serving after the second
	// attempt's failure.
	resp := dialAndCall(t, socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionEvent,
	})
	// See TestServe_ReclaimsStaleSocket above: ActionEvent with no
	// event_type is now a deterministic invalid_request, not
	// not_implemented.
	if resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("first daemon appears disrupted by the second Serve attempt: %+v", resp)
	}

	cancelA()
	select {
	case <-serveErrA:
	case <-time.After(5 * time.Second):
		t.Fatal("first Serve did not return after cancellation")
	}
}

// TestServe_MalformedRequestHandledGracefully covers acceptance (e):
// sending garbage bytes instead of a JSON request must not crash the
// server or take down its accept loop — either a ProtocolError response or
// a closed connection is acceptable, but the daemon must keep serving
// afterward.
func TestServe_MalformedRequestHandledGracefully(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveErr := make(chan error, 1)
	go func() { serveErr <- Serve(ctx, socketPath, sqlDB, cfg) }()
	waitForSocket(t, socketPath)

	conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte("{ this is not valid json !! ")); err != nil {
		t.Fatalf("write garbage: %v", err)
	}
	_ = conn.(*net.UnixConn).CloseWrite()

	buf := make([]byte, 4096)
	n, _ := conn.Read(buf) // either a response or EOF; both are fine here.
	conn.Close()

	if n > 0 {
		var resp Response
		if err := json.Unmarshal(buf[:n], &resp); err != nil {
			t.Fatalf("malformed-request response was not valid JSON: %v (raw: %q)", err, buf[:n])
		}
		if resp.Error == nil {
			t.Fatalf("want an error Response for malformed JSON, got %+v", resp)
		}
	}

	// The server must still be alive and serving normally afterward.
	// See TestServe_ReclaimsStaleSocket above: ActionEvent with no
	// event_type is now a deterministic invalid_request, not
	// not_implemented.
	resp := dialAndCall(t, socketPath, Request{Version: CurrentVersion, Action: ActionEvent})
	if resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("daemon did not survive a malformed request: %+v", resp)
	}

	cancel()
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("Serve returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancellation")
	}
}

// lockDBWriter opens a second, independent connection to the same sqlite
// file backing sqlDB, starts an exclusive write transaction on it (BEGIN
// IMMEDIATE), and holds that transaction open until release is called —
// simulating another process (e.g. a concurrent CLI invocation) holding
// the file's write lock while the daemon's own dispatch tries to write.
// This exercises db.Open's busy_timeout pragma, not Go's in-process
// connection pool (Serve's own *sql.DB already serializes to one
// connection), so a genuinely separate *sql.DB against the same path is
// required to reproduce SQLITE_BUSY.
func lockDBWriter(t *testing.T, dbPath string) (release func()) {
	t.Helper()

	lockDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open second connection to %s: %v", dbPath, err)
	}

	conn, err := lockDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("acquire raw connection: %v", err)
	}
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("BEGIN IMMEDIATE: %v", err)
	}

	return func() {
		_, _ = conn.ExecContext(context.Background(), "COMMIT")
		_ = conn.Close()
		_ = lockDB.Close()
	}
}

// TestServe_DBLockedBriefly_RetriesAndSucceeds covers the "DB locked
// briefly" half of the "DB locked" acceptance case (§38.6): a "remember"
// write into the real `memories` table fires
// internal/db/migrations/0003_memories_fts.sql's trg_memories_fts_ai
// (AFTER INSERT ... INSERT INTO memories_fts), and that FTS5-virtual-table
// write used to return SQLITE_BUSY within ~1ms instead of retrying, even
// when the competing lock was held for far less than busy_timeout —
// because PRAGMA busy_timeout (internal/db/db.go) only retries SQLITE_BUSY,
// not the SQLITE_LOCKED SQLite can surface for a virtual table write from
// inside a trigger under contention. This was mom-2ww; internal/memory's
// Create/Update/TransitionStatus/Supersede now wrap their transactions in
// db.RetryBusy, which retries both codes at the application level.
//
// The lock here is released 300ms after being acquired — far less than
// the 5000ms busy_timeout/RetryBusy budget — so a correctly-retrying write
// waits it out and succeeds instead of surfacing an error.
func TestServe_DBLockedBriefly_RetriesAndSucceeds(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Migrate(sqlDB, dbPath); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	cfg := testConfig()

	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveErr := make(chan error, 1)
	go func() { serveErr <- Serve(ctx, socketPath, sqlDB, cfg) }()
	waitForSocket(t, socketPath)

	release := lockDBWriter(t, dbPath)
	releaseOnce := sync.OnceFunc(release)
	t.Cleanup(releaseOnce)
	time.AfterFunc(300*time.Millisecond, releaseOnce)

	resp := dialAndCall(t, socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionRemember,
		CWD:     t.TempDir(),
		Remember: &RememberRequest{
			Type:      "decision",
			Title:     "survives a brief lock via retry",
			Summary:   "written while another connection briefly held the write lock (mom-2ww)",
			ProjectID: "github.com/acme/p-lock-test",
		},
	})
	if resp.Error != nil {
		t.Fatalf("want a brief lock to be retried and succeed, got error: %+v", resp)
	}
	if resp.MemoryID == "" {
		t.Fatalf("want a memory id on success, got %+v", resp)
	}

	releaseOnce()

	// The daemon must still be alive and correct after this exchange.
	followUp := dialAndCall(t, socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionRemember,
		CWD:     t.TempDir(),
		Remember: &RememberRequest{
			Type:      "decision",
			Title:     "daemon still healthy after a retried write",
			Summary:   "confirms the retry path did not corrupt or crash the daemon",
			ProjectID: "github.com/acme/p-lock-test",
		},
	})
	if followUp.Error != nil || followUp.MemoryID == "" {
		t.Fatalf("daemon did not stay healthy after a retried write: %+v", followUp)
	}

	cancel()
	select {
	case <-serveErr:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancellation")
	}
}

// TestServe_DBLockedPastBusyTimeout_FailsOpenNotHang covers the other
// half of the "DB locked" acceptance case: a lock held longer than
// db.Open's busy_timeout must not hang the daemon forever or panic it —
// SQLITE_BUSY surfaces as a structured error Response within a bounded
// time, and the daemon keeps serving other requests afterward (proving no
// corruption or crash, matching §17's fail-open contract at the daemon
// layer: a caller sees ok=true with a Response.Error, exactly the signal
// internal/hooks/claude/support.go's sendEvent already treats as a
// recovery-journal-eligible failure).
func TestServe_DBLockedPastBusyTimeout_FailsOpenNotHang(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Migrate(sqlDB, dbPath); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	cfg := testConfig()

	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveErr := make(chan error, 1)
	go func() { serveErr <- Serve(ctx, socketPath, sqlDB, cfg) }()
	waitForSocket(t, socketPath)

	// db.Open's busy_timeout is 5s (internal/db/db.go); hold the lock
	// comfortably longer so the write is guaranteed to observe SQLITE_BUSY
	// rather than racing the retry window.
	release := lockDBWriter(t, dbPath)
	t.Cleanup(release)

	conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", socketPath, err)
	}
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))

	start := time.Now()
	if err := json.NewEncoder(conn).Encode(Request{
		Version: CurrentVersion,
		Action:  ActionRemember,
		CWD:     t.TempDir(),
		Remember: &RememberRequest{
			Type:      "decision",
			Title:     "does not survive a lock past busy_timeout",
			Summary:   "written while another connection held the write lock indefinitely",
			ProjectID: "github.com/acme/p-lock-test",
		},
	}); err != nil {
		t.Fatalf("encode request: %v", err)
	}
	var resp Response
	decodeErr := json.NewDecoder(conn).Decode(&resp)
	elapsed := time.Since(start)
	conn.Close()

	if decodeErr != nil {
		t.Fatalf("daemon closed the connection instead of replying with a structured error: %v", decodeErr)
	}
	if resp.Error == nil {
		t.Fatalf("want a structured error Response when the DB stays locked past busy_timeout, got %+v", resp)
	}
	if elapsed > 7*time.Second {
		t.Fatalf("SQLITE_BUSY took %s to surface, want well within the 8s deadline (busy_timeout is 5s)", elapsed)
	}

	release()

	// The daemon must still be alive and correct after a busy error —
	// this is the "no corruption/crash" half of the acceptance case.
	followUp := dialAndCall(t, socketPath, Request{
		Version: CurrentVersion,
		Action:  ActionRemember,
		CWD:     t.TempDir(),
		Remember: &RememberRequest{
			Type:      "decision",
			Title:     "daemon still healthy after a busy error",
			Summary:   "confirms the earlier SQLITE_BUSY did not corrupt or crash the daemon",
			ProjectID: "github.com/acme/p-lock-test",
		},
	})
	if followUp.Error != nil || followUp.MemoryID == "" {
		t.Fatalf("daemon did not recover cleanly after a busy error: %+v", followUp)
	}

	cancel()
	select {
	case <-serveErr:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancellation")
	}
}
