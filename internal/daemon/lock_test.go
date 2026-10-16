// lock_test.go proves point 4 of mom-7gy.6's scope ("Handle DB-locked
// gracefully"): even though internal/db.Open's SetMaxOpenConns(1) plus its
// 5s busy_timeout should make a SQLITE_BUSY/"database is locked" error
// unreachable from the daemon's own single connection in normal operation
// (see concurrency_test.go), if one somehow did surface — e.g. a second,
// independent connection to the same file holding a write lock, as a
// backup CLI process or a corrupted pool might — Dispatch must turn it
// into a clean ProtocolError response, never a panic and never a raw
// unhandled error.
//
// This is deliberately simulated with a dedicated, artificially short
// busy_timeout on the connection Dispatch uses here (see the PRAGMA
// override below). That pragma no longer bounds the actual wait, though:
// internal/memory.Store's writes wrap their transactions in
// db.RetryBusy(db.BusyRetryBudget, ...) (added for mom-2ww, since SQLite's
// busy_timeout does not retry the SQLITE_LOCKED the memories_fts FTS5
// triggers can surface), an application-level retry independent of any
// connection's PRAGMA. So this test still runs out its full ~5s
// BusyRetryBudget before Dispatch returns a clean error — see the 8s
// watchdog below, matching TestServe_DBLockedPastBusyTimeout_FailsOpenNotHang
// in server_test.go.
package daemon

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mom/internal/db"
)

func TestDispatch_DatabaseLockedHandledGracefully(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock.db")

	sqlDB, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Migrate(sqlDB, path); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}

	// Shorten this connection's busy_timeout drastically (from the
	// production 5000ms) so a genuine SQLITE_BUSY surfaces in
	// milliseconds instead of requiring this test to hold a lock for 5+
	// real seconds. This only overrides the pragma on this test's own
	// connection, not production behavior (internal/db.Open is untouched).
	if _, err := sqlDB.Exec("PRAGMA busy_timeout=50"); err != nil {
		t.Fatalf("shorten busy_timeout: %v", err)
	}

	// A second, independent connection to the same file (its own
	// connection pool, its own default 5s busy_timeout — irrelevant here
	// since it never waits on anyone) that takes and holds the write lock
	// for the duration of the test, simulating contention severe enough
	// that sqlDB's shortened busy_timeout can't ride it out.
	blockerDB, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open (blocker): %v", err)
	}
	t.Cleanup(func() { blockerDB.Close() })

	blockerTx, err := blockerDB.Begin()
	if err != nil {
		t.Fatalf("blocker: begin: %v", err)
	}
	// A plain BEGIN is deferred in SQLite and takes no lock until the
	// first write; force lock acquisition now with an actual write.
	if _, err := blockerTx.Exec(
		`INSERT INTO memories (id, type, status, title, summary) VALUES (?, ?, ?, ?, ?)`,
		"D-lockholder", "decision", "candidate", "lock holder", "lock holder",
	); err != nil {
		t.Fatalf("blocker: acquire write lock: %v", err)
	}
	defer func() { _ = blockerTx.Rollback() }()

	cfg := testConfig()
	var resp Response
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("Dispatch panicked under lock contention instead of returning a clean error response: %v", r)
			}
		}()
		resp = Dispatch(context.Background(), sqlDB, cfg, Request{
			Version: CurrentVersion,
			Action:  ActionRemember,
			Remember: &RememberRequest{
				Type:    "learning",
				Title:   "should fail gracefully under contention",
				Summary: "should fail gracefully under contention",
			},
		})
	}()

	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("Dispatch did not return within 8s under lock contention (looks hung, not gracefully handled)")
	}

	// Now that Dispatch has returned, release the blocker's lock so
	// cleanup (closing both *sql.DB handles) doesn't itself hang.
	if err := blockerTx.Rollback(); err != nil {
		t.Fatalf("blocker: rollback: %v", err)
	}

	if resp.Error == nil {
		t.Fatalf("want a clean ProtocolError under lock contention (lock held throughout, past BusyRetryBudget), got a successful Response: %+v", resp)
	}
	msg := strings.ToLower(resp.Error.Message)
	if !strings.Contains(msg, "lock") && !strings.Contains(msg, "busy") {
		t.Fatalf("want a lock/busy-shaped error message, got %+v (this test may no longer be exercising real contention)", resp.Error)
	}
	if resp.Error.Code != ErrCodeInternal {
		t.Fatalf("want error code %q for a DB-level failure, got %+v", ErrCodeInternal, resp.Error)
	}
}
