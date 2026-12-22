// Package recovery implements the recovery journal from
// MOM_IMPLEMENTATION_PLAN_v2.md §17 (Hook Failure Policy) and §18
// (Recovery Journal), bd task mom-7gy.7.
//
// When a hook cannot reach the daemon (see internal/daemon/client.go's
// fail-open Call/TryContext), it must not block or fail the agent — it
// instead writes a minimal record of what happened to a file under
// Paths.RecoveryDir (WriteEvent), and moves on. When the daemon next
// starts, it imports every such file exactly once (Import), so the event
// is not silently lost, then removes the imported file.
//
// The actual event TYPES (prompt/edit/command/test/error/...) and their
// durable storage are owned by the future event-journal work (mom-1ck.3,
// not yet built as of this task). RecoveryEvent is deliberately generic —
// it captures the flat shape from §18's example plus a free-form payload
// for anything else — and Import's per-event handling is a placeholder
// (see Import's doc comment) until that events table exists. This
// package's job is the file-level "exactly once" import mechanics: a
// recovery file is either fully imported (and gone) or not yet imported
// (and still on disk) — never partially, and never reprocessed.
package recovery

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mom/internal/events"
	"mom/internal/journal"
	"mom/internal/project"
	"mom/internal/redaction"
)

// RecoveryEvent is the minimal, forward-compatible shape written to a
// recovery file by a hook that cannot reach the daemon, per §18's example:
//
//	{"type":"prompt","session":"...","project":"...","timestamp":"..."}
//
// Payload carries any additional fields a caller wants to preserve without
// this package needing to know about them — it round-trips through
// json.RawMessage untouched.
type RecoveryEvent struct {
	Type      string          `json:"type"`
	Session   string          `json:"session"`
	Project   string          `json:"project"`
	Timestamp time.Time       `json:"timestamp"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// recoveryFileExt is the required suffix for recovery files, matching
// §18's "*.jsonl" glob. Anything else in the recovery directory is left
// alone by both WriteEvent and Import.
const recoveryFileExt = ".jsonl"

// WriteEvent appends ev as one JSON line to a newly created, uniquely
// named file under recoveryDir.
//
// Each call creates its own file rather than appending to one shared file:
// hook invocations are short-lived, one-process-per-call, so there is no
// in-process way to serialize concurrent appends across them, and §18's
// "*.jsonl" (plural) naming already implies multiple files are expected.
// Giving every call its own file sidesteps concurrent-append correctness
// entirely — there is never more than one writer for a given file.
func WriteEvent(recoveryDir string, ev RecoveryEvent) error {
	// §30.1 requires secrets be redacted before a payload is journaled.
	// Redact only Payload (the free-form part a caller controls) — Type/
	// Session/Project/Timestamp are structural metadata, not payload.
	if len(ev.Payload) > 0 {
		redacted, err := redaction.RedactJSON(ev.Payload)
		if err != nil {
			return fmt.Errorf("recovery: redact event payload: %w", err)
		}
		ev.Payload = json.RawMessage(redacted)
	}

	data, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("recovery: marshal event: %w", err)
	}
	data = append(data, '\n')

	name, err := recoveryFileName()
	if err != nil {
		return err
	}
	path := filepath.Join(recoveryDir, name)

	return writeFileThenRename(path, data)
}

// writeFileThenRename makes path appear only once it is complete, so a running
// Import can never read half a record and then delete the file.
func writeFileThenRename(path string, data []byte) error {
	partial := path + ".partial"
	if err := os.WriteFile(partial, data, 0o600); err != nil {
		return fmt.Errorf("recovery: write recovery file %s: %w", path, err)
	}
	if err := os.Rename(partial, path); err != nil {
		_ = os.Remove(partial)
		return fmt.Errorf("recovery: publish recovery file %s: %w", path, err)
	}
	return nil
}

// recoveryFileName generates a unique "*.jsonl" filename for one WriteEvent
// call: a millisecond timestamp (for rough chronological ordering when
// listing the directory) followed by a random hex suffix (for uniqueness
// across concurrent hook processes, which may start within the same
// millisecond). crypto/rand is used rather than a UUID library, matching
// internal/project/fallback.go's newLocalProjectID pattern — this is
// internal bookkeeping, not worth a new dependency.
func recoveryFileName() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("recovery: generate recovery filename suffix: %w", err)
	}
	return fmt.Sprintf("%d-%s%s", time.Now().UnixNano(), hex.EncodeToString(buf), recoveryFileExt), nil
}

// Import scans recoveryDir for "*.jsonl" recovery files and imports each
// one exactly once: a file already recorded in the imported_recovery_files
// table (added by migration 0008) is skipped as already-done (and, if it
// is still on disk — e.g. a prior run crashed after marking it imported
// but before deleting it — it is cleaned up); a not-yet-imported file has
// its events parsed line by line (a malformed/partial line, e.g. from a
// hook process that crashed mid-write, is skipped and counted rather than
// aborting the file) and is then, in one transaction, marked imported and
// deleted.
//
// Marking-then-deleting (rather than deleting-then-marking) is the safe
// order for exactly-once semantics under a crash: if the process dies
// between the two, a retry finds the file already marked and simply
// finishes the harmless part (deleting a file that's already fully
// accounted for). The reverse order could lose the file's record entirely
// if it crashed after deleting but before marking.
//
// Each successfully parsed event is converted to an internal/events.Event
// and persisted via internal/journal.Store, in the SAME transaction that
// marks the file imported — so a crash can never durably record one
// without the other: either both the events and the imported-marker land,
// or neither does and the next Import retries the whole file from
// scratch. A line whose "type" is not one of internal/events' recognized
// EventTypes is skipped and counted alongside malformed JSON lines, for
// the same reason a truncated line is skipped: forward/backward
// compatibility with recovery files written by a different mom version
// should degrade to "lose this one line", never "abort the whole file".
//
// imported counts recovery files actually imported in this call (not
// previously-imported files that were skipped/cleaned up, and not the
// individual events within them).
func Import(ctx context.Context, db *sql.DB, recoveryDir string) (imported int, err error) {
	store := journal.NewStore(db)

	entries, err := os.ReadDir(recoveryDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("recovery: read recovery dir %s: %w", recoveryDir, err)
	}

	// One unreadable file must not block every file after it.
	var failures []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), recoveryFileExt) {
			continue
		}
		name := entry.Name()
		path := filepath.Join(recoveryDir, name)

		alreadyImported, err := isImported(ctx, db, name)
		if err != nil {
			return imported, err
		}
		if alreadyImported {
			// A prior run marked this file imported but did not (or could
			// not) delete it, e.g. a crash between the two steps. It is
			// already fully accounted for; just finish the cleanup.
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return imported, fmt.Errorf("recovery: remove already-imported file %s: %w", path, err)
			}
			continue
		}

		if err := importFile(ctx, db, store, path, name); err != nil {
			failures = append(failures, quarantineIfUnreadable(path, err))
			continue
		}
		imported++
	}

	return imported, errors.Join(failures...)
}

// quarantineIfUnreadable renames a file that can never be imported so later
// runs skip it, keeping its content for inspection. Other failures may be
// temporary and leave the file in place.
func quarantineIfUnreadable(path string, cause error) error {
	if !errors.Is(cause, bufio.ErrTooLong) {
		return cause
	}
	if err := os.Rename(path, path+".bad"); err != nil {
		return errors.Join(cause, fmt.Errorf("recovery: quarantine %s: %w", path, err))
	}
	return cause
}

// isImported reports whether filename already has a row in
// imported_recovery_files.
func isImported(ctx context.Context, db *sql.DB, filename string) (bool, error) {
	var exists int
	err := db.QueryRowContext(ctx,
		`SELECT 1 FROM imported_recovery_files WHERE filename = ?`, filename,
	).Scan(&exists)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("recovery: check imported_recovery_files for %s: %w", filename, err)
	}
	return true, nil
}

// importFile parses every line of the recovery file at path, then, within
// one transaction, persists each recognized event via store, records
// filename as imported, and deletes the file.
func importFile(ctx context.Context, db *sql.DB, store *journal.Store, path, filename string) error {
	recoveryEvents, skipped, err := parseRecoveryFile(path)
	if err != nil {
		return err
	}

	var unconvertible int
	convertedEvents := make([]events.Event, 0, len(recoveryEvents))
	for _, ev := range recoveryEvents {
		converted, ok := toEvent(ev)
		if !ok {
			unconvertible++
			continue
		}
		if cwd, ok := converted.Payload["cwd"].(string); ok && strings.TrimSpace(cwd) != "" {
			key, found, err := project.LookupDirectoryProject(ctx, db, cwd)
			if err != nil {
				return fmt.Errorf("recovery: resolve directory for %s: %w", filename, err)
			}
			if found {
				converted.ProjectID = key
			}
		}
		convertedEvents = append(convertedEvents, converted)
	}

	if skipped > 0 || unconvertible > 0 {
		log.Printf("recovery: import %s: skipped %d malformed line(s), %d unconvertible event(s)", filename, skipped, unconvertible)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("recovery: begin import transaction for %s: %w", filename, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful Commit

	for i, ev := range convertedEvents {
		if ev.ProjectID != "" {
			key, err := project.ResolveAlias(ctx, tx, ev.ProjectID)
			if err != nil {
				return fmt.Errorf("recovery: resolve project for %s: %w", filename, err)
			}
			ev.ProjectID = key
		}
		if err := store.WriteEventTx(ctx, tx, ev); err != nil {
			return fmt.Errorf("recovery: import %s: persist event %d: %w", filename, i, err)
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO imported_recovery_files (filename) VALUES (?)`, filename,
	); err != nil {
		return fmt.Errorf("recovery: mark %s imported: %w", filename, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("recovery: commit import of %s: %w", filename, err)
	}

	// Marked-then-delete (see Import's doc comment): the mark is already
	// durable at this point, so a crash before the file is removed just
	// leaves cleanup for the next Import run (handled by the
	// already-imported branch above), not a duplicate import.
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("recovery: remove imported file %s: %w", path, err)
	}
	return nil
}

// parseRecoveryFile reads path line by line, parsing each non-blank line
// as a RecoveryEvent. A line that fails to parse (e.g. truncated JSON from
// a hook process that crashed mid-write) is skipped and counted in
// skipped, rather than aborting the whole file.
func parseRecoveryFile(path string) (events []RecoveryEvent, skipped int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, fmt.Errorf("recovery: open recovery file %s: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	// Recovery lines are small, flat JSON objects, but a generous max
	// token size guards against an unexpectedly large Payload without
	// silently truncating/erroring on otherwise-valid input.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var ev RecoveryEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			skipped++
			continue
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		return events, skipped, fmt.Errorf("recovery: scan recovery file %s: %w", path, err)
	}

	return events, skipped, nil
}

// toEvent converts a RecoveryEvent's flat, forward-compatible shape into
// an internal/events.Event ready for journal.Store, or reports ok=false
// if it cannot: either ev.Type is not one of internal/events' recognized
// EventTypes (e.g. a recovery file written by a newer/older mom version),
// or ev.Payload is present but not a JSON object. Both are treated the
// same as a malformed line elsewhere in this package — skip and count,
// never abort the whole file.
func toEvent(ev RecoveryEvent) (events.Event, bool) {
	typ := events.EventType(ev.Type)
	if !typ.Valid() {
		return events.Event{}, false
	}

	payload := map[string]interface{}{}
	if len(ev.Payload) > 0 {
		if err := json.Unmarshal(ev.Payload, &payload); err != nil {
			return events.Event{}, false
		}
	}

	projectID := ev.Project
	if projectID == "" {
		// Files written before hooks recorded Project (every event
		// journaled up to that point) carry their cwd in the payload and
		// nothing else. Recovering the project key from it here is what
		// keeps those events from importing as global-scope, where
		// project-scoped retrieval can never see them. A cwd that no
		// longer resolves — the repository was moved or deleted while the
		// daemon was down — simply leaves the event unscoped, exactly as
		// it would have been anyway.
		if cwd, ok := payload["cwd"].(string); ok {
			projectID = detectProjectKey(cwd)
		}
	}

	return events.Event{
		Type:      typ,
		SessionID: ev.Session,
		ProjectID: projectID,
		Timestamp: ev.Timestamp,
		Payload:   payload,
	}, true
}

// detectProjectKey resolves dir to a mom project key, returning "" for
// any failure. Import runs inside the daemon, which does have a database
// handle, but the local: fallback identity is deliberately not minted
// here: importing a week-old event is not the right moment to create a
// new project identity, and a git-remote-derived key is the only one that
// can be matched against memories written by a live session anyway.
func detectProjectKey(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	key, err := project.DetectProjectKey(dir)
	if err != nil {
		return ""
	}
	return key
}
