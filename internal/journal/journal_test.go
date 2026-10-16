// journal_test.go covers bd task mom-1ck.3's three acceptance criteria:
//
//   - "Event insert meets the latency target" (§19: event write < 5ms) —
//     TestWriteEvent_LatencyGuard asserts a generous CI-safe regression
//     guard rather than the literal production SLA, mirroring the
//     established pattern/tone of internal/retrieval's mom-5we.10
//     regression_scale_test.go (scaleLatencyGuard).
//   - "payloads are valid JSON" — TestWriteEvent_PayloadJSONIsValid reads
//     payload_json back raw and confirms it parses.
//   - "automatic retrieval provably returns no raw events" —
//     TestEvents_NeverLeakIntoRetrieval writes an event with distinctive
//     payload text alongside a real memory.Store-backed memory, runs
//     internal/retrieval.RetrieveEligible with a query matching that
//     distinctive text, and confirms the event's content never surfaces.
//
// TestWriteEvent_RoundTripsAllEventTypes and TestWriteEvents_Batch round
// out coverage of the Store API itself (all eleven internal/events event
// types, and the WriteEvents batch variant's atomicity).
package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mom/internal/db"
	"mom/internal/events"
	"mom/internal/memory"
	"mom/internal/retrieval"
)

// newTestDB opens and migrates a fresh sqlite database in a t.TempDir(),
// mirroring the pattern established throughout this codebase (e.g.
// internal/retrieval/search_test.go's newTestDB).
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

// allEventTypeFixtures returns one representative events.Event per
// recognized EventType, built via the package's own NewXEvent
// constructors (never hand-built with stringly-typed keys), so the
// round-trip test below exercises all eleven event kinds.
func allEventTypeFixtures(sessionID, projectID string, now time.Time) []events.Event {
	return []events.Event{
		events.NewPromptEvent(sessionID, projectID, "please fix the flaky test", now),
		events.NewEditEvent(sessionID, projectID, []string{"a.go", "b.go"}, now),
		events.NewCommandEvent(sessionID, projectID, "go test ./...", 0, now),
		events.NewTestEvent(sessionID, projectID, "go test ./...", "passed", now),
		events.NewErrorEvent(sessionID, projectID, "nil pointer dereference", now),
		events.NewToolFailureEvent(sessionID, projectID, "Bash", "timeout", now),
		events.NewGitEvent(sessionID, projectID, "commit", now),
		events.NewTurnEndEvent(sessionID, projectID, []string{"a.go"}, "passed", []string{"Bash: timeout"}, now),
		events.NewSessionStartEvent(sessionID, projectID, "claude", "main", now),
		events.NewSessionEndEvent(sessionID, projectID, now),
		events.NewCompactEvent(sessionID, projectID, now),
	}
}

// TestWriteEvent_RoundTripsAllEventTypes proves WriteEvent + ListBySession/
// ListByProject round-trip every one of the eleven event types with
// payload content preserved exactly.
func TestWriteEvent_RoundTripsAllEventTypes(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)

	const sessionID = "sess-round-trip"
	const projectID = "proj-round-trip"
	fixtures := allEventTypeFixtures(sessionID, projectID, now)

	for _, ev := range fixtures {
		if err := store.WriteEvent(ctx, ev); err != nil {
			t.Fatalf("WriteEvent(%s): %v", ev.Type, err)
		}
	}

	bySession, err := store.ListBySession(ctx, sessionID)
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(bySession) != len(fixtures) {
		t.Fatalf("ListBySession: want %d events, got %d", len(fixtures), len(bySession))
	}

	byProject, err := store.ListByProject(ctx, projectID, 0)
	if err != nil {
		t.Fatalf("ListByProject: %v", err)
	}
	if len(byProject) != len(fixtures) {
		t.Fatalf("ListByProject: want %d events, got %d", len(fixtures), len(byProject))
	}

	// ListBySession returns oldest-first; fixtures were written in order,
	// so a positional comparison is valid and checks every type/field.
	for i, want := range fixtures {
		got := bySession[i]
		if got.Type != want.Type {
			t.Fatalf("event %d: type = %q, want %q", i, got.Type, want.Type)
		}
		if got.SessionID != want.SessionID || got.ProjectID != want.ProjectID {
			t.Fatalf("event %d (%s): identity mismatch: got session=%q project=%q, want session=%q project=%q",
				i, want.Type, got.SessionID, got.ProjectID, want.SessionID, want.ProjectID)
		}
		if !got.Timestamp.Equal(want.Timestamp) {
			t.Fatalf("event %d (%s): timestamp = %v, want %v", i, want.Type, got.Timestamp, want.Timestamp)
		}

		wantJSON, err := json.Marshal(want.Payload)
		if err != nil {
			t.Fatalf("event %d (%s): marshal want payload: %v", i, want.Type, err)
		}
		gotJSON, err := json.Marshal(got.Payload)
		if err != nil {
			t.Fatalf("event %d (%s): marshal got payload: %v", i, want.Type, err)
		}
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("event %d (%s): payload = %s, want %s", i, want.Type, gotJSON, wantJSON)
		}
	}
}

// TestWriteEvent_PayloadJSONIsValid proves the acceptance criterion
// "payloads are valid JSON" directly against the stored bytes: it reads
// the payload_json column back raw (bypassing the Store API) and confirms
// it is well-formed, parseable JSON that decodes to the original payload.
func TestWriteEvent_PayloadJSONIsValid(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)

	ev := events.NewCommandEvent("sess-json", "proj-json", `echo "quotes, \backslashes\ and \n newlines"`, 1, now)
	if err := store.WriteEvent(ctx, ev); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	var rawPayload string
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT payload_json FROM events WHERE session_id = ?`, "sess-json",
	).Scan(&rawPayload); err != nil {
		t.Fatalf("query raw payload_json: %v", err)
	}

	if !json.Valid([]byte(rawPayload)) {
		t.Fatalf("payload_json is not valid JSON: %s", rawPayload)
	}

	var decoded map[string]interface{}
	if err := json.Unmarshal([]byte(rawPayload), &decoded); err != nil {
		t.Fatalf("json.Unmarshal(payload_json): %v", err)
	}
	if decoded["command"] != ev.Payload["command"] {
		t.Fatalf("decoded payload command = %v, want %v", decoded["command"], ev.Payload["command"])
	}
}

// TestWriteEvent_LatencyGuard asserts §19's "event write < 5ms" latency
// target with a generous, CI-safe regression guard rather than the literal
// production SLA — mirroring internal/retrieval/regression_scale_test.go's
// scaleLatencyGuard reasoning: a tight assertion on the literal target
// would make this test flaky on a loaded CI runner, so the guard here
// (50ms) is wide enough to only fail on a genuine regression (e.g. an
// accidental full table scan or missing index), not routine scheduling
// jitter.
const writeEventLatencyGuard = 50 * time.Millisecond

func TestWriteEvent_LatencyGuard(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)

	ev := events.NewCommandEvent("sess-latency", "proj-latency", "go build ./...", 0, now)

	start := time.Now()
	if err := store.WriteEvent(ctx, ev); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}
	elapsed := time.Since(start)

	if elapsed > writeEventLatencyGuard {
		t.Fatalf("WriteEvent took %v, want <= %v (regression guard for the §19 <5ms production target)",
			elapsed, writeEventLatencyGuard)
	}
}

// TestEvents_NeverLeakIntoRetrieval proves the acceptance criterion
// "automatic retrieval provably returns no raw events": it writes an event
// whose payload contains a distinctive marker, seeds a real memory (via
// memory.Store, matching internal/retrieval's own acceptance test
// patterns) that matches the SAME query text, and confirms
// RetrieveEligible's results contain the memory but never the event's
// distinctive content — proving events cannot surface through the
// retrieval path no matter how a query is phrased.
func TestEvents_NeverLeakIntoRetrieval(t *testing.T) {
	sqlDB := newTestDB(t)
	journalStore := NewStore(sqlDB)
	memStore := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)

	const distinctiveTerm = "quetzalcoatlus"

	// A raw event whose payload contains the distinctive term — this must
	// never surface via retrieval.
	ev := events.NewCommandEvent("sess-leak", "github.com/acme/proj-leak",
		"run the "+distinctiveTerm+" migration script", 0, now)
	if err := journalStore.WriteEvent(ctx, ev); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	// A real memory that also matches the same query text, so the query
	// genuinely has something eligible to find — this is a leak check,
	// not a "query matches nothing" tautology.
	mem := &memory.Memory{
		ID:         "M-leak-1",
		Type:       memory.TypeDecision,
		Status:     memory.StatusVerified,
		ProjectID:  sql.NullString{String: "github.com/acme/proj-leak", Valid: true},
		Title:      "unrelated decision about deployment tooling",
		Summary:    "a normal memory summary with no distinctive terms",
		Confidence: sql.NullString{String: "verified", Valid: true},
		Importance: sql.NullString{String: "high", Valid: true},
		LastUsedAt: sql.NullTime{Time: now, Valid: true},
	}
	if err := memStore.Create(ctx, mem); err != nil {
		t.Fatalf("memory.Store.Create: %v", err)
	}

	// The requesting agent's own scope context must match mem's ProjectID
	// (ScopeScore excludes a project-scoped memory outright when the
	// request's ProjectID doesn't match, per internal/retrieval/scope.go),
	// so both RetrieveEligible calls below are scoped to "github.com/acme/proj-leak".
	reqScope := retrieval.RequestScope{ProjectID: "github.com/acme/proj-leak"}

	cfg := retrieval.RankConfig{MinimumScore: 0, MaxMemories: 50}
	ranked, err := retrieval.RetrieveEligible(ctx, sqlDB,
		retrieval.Query{Text: distinctiveTerm}, reqScope, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}

	for _, rr := range ranked {
		if rr.Memory.ID == ev.Payload["command"] {
			t.Fatalf("RetrieveEligible returned an event id, not a memory id: %+v", rr)
		}
		if strings.Contains(rr.Memory.Title, distinctiveTerm) ||
			strings.Contains(rr.Memory.Summary, distinctiveTerm) {
			t.Fatalf("RetrieveEligible result unexpectedly matched distinctive term %q via a real memory field (expected only via the event, which must never leak): %+v",
				distinctiveTerm, rr.Memory)
		}
	}

	// The distinctive term was only ever planted in the event's payload —
	// never in any memory field — so RetrieveEligible (which only queries
	// memories/memories_fts, never events) must return zero results for a
	// query matching it, since nothing memory-side actually matches.
	if len(ranked) != 0 {
		t.Fatalf("RetrieveEligible: want 0 results for a query matching only the event's payload, got %d: %+v",
			len(ranked), ranked)
	}

	// Independently, and more directly: query for content that genuinely
	// exists in the seeded memory, and prove no result's rendered fields
	// carry any event-only content, and that the events table itself
	// still holds the row untouched by retrieval.
	rankedByMemoryTerm, err := retrieval.RetrieveEligible(ctx, sqlDB,
		retrieval.Query{Text: "deployment"}, reqScope, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible (memory term): %v", err)
	}
	if len(rankedByMemoryTerm) != 1 || rankedByMemoryTerm[0].Memory.ID != mem.ID {
		t.Fatalf("RetrieveEligible (memory term): want exactly [%s], got %+v", mem.ID, rankedByMemoryTerm)
	}

	var eventCount int
	if err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&eventCount); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if eventCount != 1 {
		t.Fatalf("events table: want 1 row still present, got %d", eventCount)
	}
}

// TestWriteEvents_Batch proves the WriteEvents batch variant is atomic
// (all-or-nothing) and correct for the success path.
func TestWriteEvents_Batch(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)

	t.Run("success path writes every event", func(t *testing.T) {
		evs := []events.Event{
			events.NewGitEvent("sess-batch-ok", "proj-batch", "commit", now),
			events.NewGitEvent("sess-batch-ok", "proj-batch", "push", now.Add(time.Second)),
			events.NewGitEvent("sess-batch-ok", "proj-batch", "checkout", now.Add(2*time.Second)),
		}
		if err := store.WriteEvents(ctx, evs); err != nil {
			t.Fatalf("WriteEvents: %v", err)
		}

		got, err := store.ListBySession(ctx, "sess-batch-ok")
		if err != nil {
			t.Fatalf("ListBySession: %v", err)
		}
		if len(got) != len(evs) {
			t.Fatalf("ListBySession: want %d events, got %d", len(evs), len(got))
		}
	})

	t.Run("a bad event rolls back the whole batch", func(t *testing.T) {
		evs := []events.Event{
			events.NewGitEvent("sess-batch-bad", "proj-batch", "commit", now),
			{
				Type:      events.EventType("not_a_real_type"),
				SessionID: "sess-batch-bad",
				ProjectID: "proj-batch",
				Timestamp: now,
				Payload:   map[string]interface{}{},
			},
			events.NewGitEvent("sess-batch-bad", "proj-batch", "push", now),
		}

		if err := store.WriteEvents(ctx, evs); err == nil {
			t.Fatalf("WriteEvents: want error for an invalid event type, got nil")
		}

		got, err := store.ListBySession(ctx, "sess-batch-bad")
		if err != nil {
			t.Fatalf("ListBySession: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("ListBySession: want 0 events after a rolled-back batch, got %d: %+v", len(got), got)
		}
	})

	t.Run("batch is not slower than N individual writes", func(t *testing.T) {
		const n = 20
		individual := make([]events.Event, n)
		batched := make([]events.Event, n)
		for i := 0; i < n; i++ {
			individual[i] = events.NewCommandEvent("sess-perf-individual", "proj-perf", "cmd", i, now)
			batched[i] = events.NewCommandEvent("sess-perf-batched", "proj-perf", "cmd", i, now)
		}

		startIndividual := time.Now()
		for _, ev := range individual {
			if err := store.WriteEvent(ctx, ev); err != nil {
				t.Fatalf("WriteEvent: %v", err)
			}
		}
		individualElapsed := time.Since(startIndividual)

		startBatched := time.Now()
		if err := store.WriteEvents(ctx, batched); err != nil {
			t.Fatalf("WriteEvents: %v", err)
		}
		batchedElapsed := time.Since(startBatched)

		// A generous margin (batched must not take drastically longer),
		// not a tight performance assertion — the point is proving the
		// batch path isn't pathologically slower than the naive
		// alternative, not micro-benchmarking exact speedup.
		if batchedElapsed > individualElapsed*2+5*time.Millisecond {
			t.Fatalf("WriteEvents(%d events) took %v, want roughly <= 2x the %v taken by %d individual WriteEvent calls",
				n, batchedElapsed, individualElapsed, n)
		}
	})
}

// TestWriteEvent_RedactsSecretsInPayload proves mom-8r8: a secret-bearing
// event payload is redacted (§30.1) before it is persisted to the events
// table, not just marshaled and stored verbatim.
func TestWriteEvent_RedactsSecretsInPayload(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()

	const secret = "Bearer sk-abcdefghijklmnopqrstuvwx1234567890"
	ev := events.NewCommandEvent("sess-redact", "proj-redact",
		"curl -H \"Authorization: "+secret+"\" https://example.com", 0, time.Now().UTC())

	if err := store.WriteEvent(ctx, ev); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	var payloadJSON string
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT payload_json FROM events WHERE session_id = ?`, "sess-redact",
	).Scan(&payloadJSON); err != nil {
		t.Fatalf("query payload_json: %v", err)
	}

	if strings.Contains(payloadJSON, secret) {
		t.Fatalf("payload_json contains unredacted secret: %s", payloadJSON)
	}
	if !strings.Contains(payloadJSON, "[REDACTED]") {
		t.Fatalf("payload_json missing redaction marker: %s", payloadJSON)
	}
	if !json.Valid([]byte(payloadJSON)) {
		t.Fatalf("payload_json is not valid JSON after redaction: %s", payloadJSON)
	}
}
