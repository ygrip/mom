// Package journal is mom's event journal: the "daemon is up" counterpart
// to internal/recovery's filesystem-based recovery log (which instead
// covers the "daemon is down" failure scenario — see internal/recovery's
// package doc; the two mechanisms are deliberately separate and are never
// merged).
//
// Per MOM_IMPLEMENTATION_PLAN_v2.md §8.1 (Event journal) and §45 Step 9,
// while the daemon is up every internal/events.Event it receives is
// written here as a cheap, structured, append-only row: "Raw events are
// not returned during normal memory retrieval. They exist as evidence and
// as material for future learning" (e.g. mom-u2z.1's candidate
// extraction). Store owns event *storage* (the `events` table, migration
// 0010_events.sql); internal/events owns event *shape*.
package journal

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"mom/internal/events"
	"mom/internal/redaction"
)

// Store persists internal/events.Event values to the `events` table.
type Store struct {
	db *sql.DB
}

// NewStore wraps db (already migrated to at least version 0010) for event
// journal writes/reads.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// newEventID generates a new random id for an events row: 16 bytes (128
// bits) of crypto/rand entropy, hex-encoded. This mirrors the convention
// established by internal/project's newLocalProjectID (and
// internal/workstream's id generation) — a dependency-free random hex
// string for internal-only bookkeeping ids, rather than pulling in a UUID
// library for something this small.
func newEventID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("journal: generate event id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// WriteEvent marshals ev.Payload to JSON and inserts one row into the
// `events` table. It is the single-event path — cheap enough on its own
// (one parameterized INSERT) to meet §19's "event write < 5ms" latency
// target without batching; see WriteEvents for the "batched where safe"
// multi-event path.
func (s *Store) WriteEvent(ctx context.Context, ev events.Event) error {
	id, payloadJSON, err := prepareEventRow(ev)
	if err != nil {
		return err
	}

	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO events (id, session_id, project_id, type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, ev.SessionID, ev.ProjectID, string(ev.Type), payloadJSON, ev.Timestamp.UTC(),
	); err != nil {
		return fmt.Errorf("journal: write event: %w", err)
	}
	return nil
}

// WriteEventTx inserts ev using tx instead of Store's own db handle,
// letting a caller (e.g. internal/recovery's Import) combine an event
// write with other changes — such as marking a recovery file imported —
// in one atomic transaction, so a crash mid-way can never durably record
// one without the other.
func (s *Store) WriteEventTx(ctx context.Context, tx *sql.Tx, ev events.Event) error {
	id, payloadJSON, err := prepareEventRow(ev)
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO events (id, session_id, project_id, type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, ev.SessionID, ev.ProjectID, string(ev.Type), payloadJSON, ev.Timestamp.UTC(),
	); err != nil {
		return fmt.Errorf("journal: write event (tx): %w", err)
	}
	return nil
}

// WriteEvents inserts every event in evs inside a single transaction —
// the "batched where safe" case for callers (e.g. a hook adapter flushing
// several buffered events at once) that already hold more than one Event
// and want one round trip instead of len(evs) separate ones. It is
// all-or-nothing: if marshaling or inserting any event fails, the whole
// batch is rolled back and no rows are written.
func (s *Store) WriteEvents(ctx context.Context, evs []events.Event) error {
	if len(evs) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("journal: write events: begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO events (id, session_id, project_id, type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
	)
	if err != nil {
		return fmt.Errorf("journal: write events: prepare insert: %w", err)
	}
	defer stmt.Close()

	for i, ev := range evs {
		id, payloadJSON, err := prepareEventRow(ev)
		if err != nil {
			return fmt.Errorf("journal: write events: event %d: %w", i, err)
		}
		if _, err := stmt.ExecContext(ctx,
			id, ev.SessionID, ev.ProjectID, string(ev.Type), payloadJSON, ev.Timestamp.UTC(),
		); err != nil {
			return fmt.Errorf("journal: write events: event %d: %w", i, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("journal: write events: commit: %w", err)
	}
	return nil
}

// prepareEventRow validates ev.Type and marshals ev.Payload to JSON,
// returning a freshly generated row id alongside it. Marshaling a
// map[string]interface{} built via internal/events' NewXEvent
// constructors cannot itself produce invalid JSON, but the marshal step is
// still checked explicitly (rather than assumed to always succeed) so a
// future caller that hand-builds an Event with a non-marshalable Payload
// value (e.g. a channel or func) fails loudly here instead of silently
// writing a bad row — this is what makes "payloads are valid JSON" an
// enforced invariant rather than an assumption.
func prepareEventRow(ev events.Event) (id string, payloadJSON string, err error) {
	if !ev.Type.Valid() {
		return "", "", fmt.Errorf("journal: invalid event type %q", ev.Type)
	}

	raw, err := json.Marshal(ev.Payload)
	if err != nil {
		return "", "", fmt.Errorf("journal: marshal event payload: %w", err)
	}
	if !json.Valid(raw) {
		return "", "", fmt.Errorf("journal: marshaled event payload is not valid JSON")
	}

	// §30.1 requires secrets be redacted before a payload is journaled.
	// Redact the marshaled JSON directly rather than walking ev.Payload's
	// values, since Marker ("[REDACTED]") contains no characters that can
	// break JSON syntax when substituted inside a string value.
	redacted := redaction.Redact(string(raw))
	if !json.Valid([]byte(redacted)) {
		return "", "", fmt.Errorf("journal: redacted event payload is not valid JSON")
	}
	raw = []byte(redacted)

	id, err = newEventID()
	if err != nil {
		return "", "", err
	}

	return id, string(raw), nil
}

// ListBySession returns every event recorded for sessionID, oldest first,
// for evidence/debugging purposes.
func (s *Store) ListBySession(ctx context.Context, sessionID string) ([]events.Event, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT session_id, project_id, type, payload_json, created_at FROM events WHERE session_id = ? ORDER BY created_at ASC`,
		sessionID,
	)
	if err != nil {
		return nil, fmt.Errorf("journal: list events by session: %w", err)
	}
	defer rows.Close()
	return scanEvents(rows)
}

// ListByProject returns up to limit events recorded for projectID,
// most-recent-first, for evidence/debugging purposes. limit <= 0 means no
// cap.
func (s *Store) ListByProject(ctx context.Context, projectID string, limit int) ([]events.Event, error) {
	query := `SELECT session_id, project_id, type, payload_json, created_at FROM events WHERE project_id = ? ORDER BY created_at DESC`
	args := []interface{}{projectID}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("journal: list events by project: %w", err)
	}
	defer rows.Close()
	return scanEvents(rows)
}

// scanEvents reads every row of rows into an events.Event slice,
// unmarshaling each row's payload_json column back into a
// map[string]interface{}.
func scanEvents(rows *sql.Rows) ([]events.Event, error) {
	var result []events.Event
	for rows.Next() {
		var (
			sessionID, projectID sql.NullString
			typ                  string
			payloadJSON          string
			createdAt            time.Time
		)
		if err := rows.Scan(&sessionID, &projectID, &typ, &payloadJSON, &createdAt); err != nil {
			return nil, fmt.Errorf("journal: scan event row: %w", err)
		}

		var payload map[string]interface{}
		if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
			return nil, fmt.Errorf("journal: unmarshal event payload: %w", err)
		}

		result = append(result, events.Event{
			Type:      events.EventType(typ),
			SessionID: sessionID.String,
			ProjectID: projectID.String,
			Timestamp: createdAt,
			Payload:   payload,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("journal: read event rows: %w", err)
	}
	return result, nil
}
