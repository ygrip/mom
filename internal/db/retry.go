package db

import (
	"errors"
	"time"

	sqlite "modernc.org/sqlite"
)

// SQLite's primary result codes for lock contention (stable across SQLite
// versions; see sqlite3.h). PRAGMA busy_timeout, set by Open, only retries
// SQLITE_BUSY (a cross-connection file lock). It does not retry
// SQLITE_LOCKED, which SQLite can also return for contention on a virtual
// table's internal shadow tables when the write happens inside a trigger —
// e.g. the memories_fts FTS5 sync triggers in migration 0003 racing a
// concurrent writer. RetryBusy closes that gap at the application level.
const (
	sqliteBusy   = 5
	sqliteLocked = 6
)

// BusyRetryBudget bounds RetryBusy's total retry time. It matches
// busyTimeoutMS so callers see the same effective wait budget regardless
// of which of the two codes SQLite happens to return.
const BusyRetryBudget = busyTimeoutMS * time.Millisecond

// IsBusyOrLocked reports whether err is a SQLITE_BUSY or SQLITE_LOCKED
// error from the sqlite driver, including extended-code variants (which
// share the low byte with their primary code).
func IsBusyOrLocked(err error) bool {
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	primary := sqliteErr.Code() & 0xff
	return primary == sqliteBusy || primary == sqliteLocked
}

// RetryBusy calls fn until it succeeds or returns an error that is not
// SQLITE_BUSY/SQLITE_LOCKED, retrying with a short exponential backoff
// until budget elapses. fn is always called at least once.
//
// fn should perform one complete attempt — e.g. an entire
// begin-transaction/exec/commit sequence — rather than a single statement:
// a statement that fails partway through an open transaction requires
// rolling back and starting over, not retrying in place.
func RetryBusy(budget time.Duration, fn func() error) error {
	deadline := time.Now().Add(budget)
	backoff := 5 * time.Millisecond
	for {
		err := fn()
		if err == nil || !IsBusyOrLocked(err) {
			return err
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(backoff)
		if backoff < 200*time.Millisecond {
			backoff *= 2
		}
	}
}
