package gc

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mom/internal/db"
	"mom/internal/events"
	"mom/internal/journal"
	"mom/internal/memory"
)

// newTestSQLDB opens a fresh migrated sqlite database in a tmpdir,
// mirroring internal/memory/store_test.go's newTestStore pattern.
func newTestSQLDB(t *testing.T) *sql.DB {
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

func newMemory(id string, status memory.Status, createdAt time.Time) *memory.Memory {
	return &memory.Memory{
		ID:        id,
		Type:      memory.TypeLearning,
		Status:    status,
		Title:     "test memory " + id,
		Summary:   "seeded for gc_test.go",
		CreatedAt: createdAt,
		UpdatedAt: createdAt,
	}
}

func TestRun_DeletesExpiredRawEvents(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)

	store := journal.NewStore(sqlDB)
	old := events.NewPromptEvent("s1", "p1", "old prompt", now.AddDate(0, 0, -31))
	recent := events.NewPromptEvent("s1", "p1", "recent prompt", now.AddDate(0, 0, -1))
	if err := store.WriteEvent(ctx, old); err != nil {
		t.Fatalf("seed old event: %v", err)
	}
	if err := store.WriteEvent(ctx, recent); err != nil {
		t.Fatalf("seed recent event: %v", err)
	}

	result, err := Run(ctx, sqlDB, Options{EventsDays: 30, FailedEventsDays: 90, CandidateExpiryDays: 30}, now)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.EventsDeleted != 1 {
		t.Errorf("EventsDeleted = %d, want 1", result.EventsDeleted)
	}

	remaining, err := store.ListBySession(ctx, "s1")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(remaining) != 1 || remaining[0].Payload["prompt"] != "recent prompt" {
		t.Errorf("remaining events = %+v, want only the recent one", remaining)
	}
}

func TestRun_FailedEventsGetLongerRetention(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)

	store := journal.NewStore(sqlDB)
	// 45 days old: past the 30-day raw window but well inside the 90-day
	// failed-event window, so a tool_failure event here must survive while
	// an equally-old prompt event would not.
	failure := events.NewToolFailureEvent("s1", "p1", "Bash", "exit 1", now.AddDate(0, 0, -45))
	prompt := events.NewPromptEvent("s1", "p1", "old prompt", now.AddDate(0, 0, -45))
	if err := store.WriteEvent(ctx, failure); err != nil {
		t.Fatalf("seed failure event: %v", err)
	}
	if err := store.WriteEvent(ctx, prompt); err != nil {
		t.Fatalf("seed prompt event: %v", err)
	}

	result, err := Run(ctx, sqlDB, Options{EventsDays: 30, FailedEventsDays: 90, CandidateExpiryDays: 30}, now)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.EventsDeleted != 1 {
		t.Fatalf("EventsDeleted = %d, want 1 (only the prompt event)", result.EventsDeleted)
	}

	remaining, err := store.ListBySession(ctx, "s1")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(remaining) != 1 || remaining[0].Type != events.EventToolFailure {
		t.Errorf("remaining events = %+v, want only the tool_failure event to survive", remaining)
	}
}

func TestRun_NeverDeletesVerifiedOrSupersededMemory(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)
	ancient := now.AddDate(-2, 0, 0)

	memStore := memory.NewStore(sqlDB)
	verified := newMemory("D-verified", memory.StatusVerified, ancient)
	superseded := newMemory("D-superseded", memory.StatusSuperseded, ancient)
	if err := memStore.Create(ctx, verified); err != nil {
		t.Fatalf("create verified: %v", err)
	}
	if err := memStore.Create(ctx, superseded); err != nil {
		t.Fatalf("create superseded: %v", err)
	}

	if _, err := Run(ctx, sqlDB, Options{EventsDays: 30, FailedEventsDays: 90, CandidateExpiryDays: 30}, now); err != nil {
		t.Fatalf("Run: %v", err)
	}

	got, err := memStore.Get(ctx, "D-verified")
	if err != nil {
		t.Fatalf("Get(D-verified) after gc: %v", err)
	}
	if got.Status != memory.StatusVerified {
		t.Errorf("verified memory status changed to %q by gc", got.Status)
	}

	got, err = memStore.Get(ctx, "D-superseded")
	if err != nil {
		t.Fatalf("Get(D-superseded) after gc: %v", err)
	}
	if got.Status != memory.StatusSuperseded {
		t.Errorf("superseded memory status changed to %q by gc", got.Status)
	}
}

func TestRun_ExpiresStaleCandidatesOnly(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)

	memStore := memory.NewStore(sqlDB)
	stale := newMemory("D-stale", memory.StatusCandidate, now.AddDate(0, 0, -31))
	fresh := newMemory("D-fresh", memory.StatusCandidate, now.AddDate(0, 0, -1))
	if err := memStore.Create(ctx, stale); err != nil {
		t.Fatalf("create stale candidate: %v", err)
	}
	if err := memStore.Create(ctx, fresh); err != nil {
		t.Fatalf("create fresh candidate: %v", err)
	}

	result, err := Run(ctx, sqlDB, Options{EventsDays: 30, FailedEventsDays: 90, CandidateExpiryDays: 30}, now)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.CandidatesExpired != 1 {
		t.Errorf("CandidatesExpired = %d, want 1", result.CandidatesExpired)
	}

	got, err := memStore.Get(ctx, "D-stale")
	if err != nil {
		t.Fatalf("Get(D-stale): %v", err)
	}
	if got.Status != memory.StatusInvalidated {
		t.Errorf("stale candidate status = %q, want invalidated", got.Status)
	}

	got, err = memStore.Get(ctx, "D-fresh")
	if err != nil {
		t.Fatalf("Get(D-fresh): %v", err)
	}
	if got.Status != memory.StatusCandidate {
		t.Errorf("fresh candidate status = %q, want unchanged candidate", got.Status)
	}
}

func TestRun_CleansOrphanRows(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)

	// Foreign keys have ON DELETE CASCADE (migration 0002), so producing a
	// genuine orphan requires bypassing that: disable enforcement for this
	// setup, insert a memory + its tag/evidence, delete the memory
	// directly (leaving the child rows behind), then restore enforcement
	// before calling Run — proving gc's sweep is a real belt-and-suspenders
	// check, not something that only "works" because FKs already prevent
	// orphans from existing.
	if _, err := sqlDB.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("disable foreign_keys: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO memories (id, type, status, title, summary, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"D-orphan-parent", "learning", "active", "t", "s", now, now); err != nil {
		t.Fatalf("insert parent: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO memory_tags (memory_id, tag) VALUES (?, ?)`, "D-orphan-parent", "orphan-tag"); err != nil {
		t.Fatalf("insert tag: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO memory_evidence (memory_id, evidence) VALUES (?, ?)`, "D-orphan-parent", "orphan-evidence"); err != nil {
		t.Fatalf("insert evidence: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `DELETE FROM memories WHERE id = ?`, "D-orphan-parent"); err != nil {
		t.Fatalf("delete parent without cascade: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		t.Fatalf("restore foreign_keys: %v", err)
	}

	result, err := Run(ctx, sqlDB, Options{EventsDays: 30, FailedEventsDays: 90, CandidateExpiryDays: 30}, now)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.OrphanTagsDeleted != 1 {
		t.Errorf("OrphanTagsDeleted = %d, want 1", result.OrphanTagsDeleted)
	}
	if result.OrphanEvidenceDeleted != 1 {
		t.Errorf("OrphanEvidenceDeleted = %d, want 1", result.OrphanEvidenceDeleted)
	}

	var count int
	if err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_tags WHERE memory_id = ?`, "D-orphan-parent").Scan(&count); err != nil {
		t.Fatalf("count remaining tags: %v", err)
	}
	if count != 0 {
		t.Errorf("orphan tag row survived gc")
	}
}

func TestRun_ProcessesRecoveryBacklog(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)

	recoveryDir := t.TempDir()
	line := `{"type":"prompt","session":"s1","project":"p1","payload":{"prompt":"hi"},"timestamp":"` +
		now.Format(time.RFC3339) + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(recoveryDir, "1-abc.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatalf("write recovery file: %v", err)
	}

	result, err := Run(ctx, sqlDB, Options{
		EventsDays: 30, FailedEventsDays: 90, CandidateExpiryDays: 30, RecoveryDir: recoveryDir,
	}, now)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.RecoveryFilesImported != 1 {
		t.Errorf("RecoveryFilesImported = %d, want 1", result.RecoveryFilesImported)
	}
	if result.RecoveryFilesOnDiskAfter != 0 {
		t.Errorf("RecoveryFilesOnDiskAfter = %d, want 0 (Import already deletes on success)", result.RecoveryFilesOnDiskAfter)
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(ctx, "s1")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("imported events = %d, want 1", len(got))
	}
}

// TestRun_SafeAlongsideConcurrentWriters proves §31's "gc is safe to run
// while the daemon serves traffic": simulated daemon traffic (memory
// creates/updates/event writes on other goroutines, standing in for
// concurrent hook/dispatch activity) never errors while a gc sweep runs
// concurrently, and vice versa — db.RetryBusy on both sides absorbs any
// SQLITE_BUSY/SQLITE_LOCKED contention rather than surfacing it.
func TestRun_SafeAlongsideConcurrentWriters(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)

	memStore := memory.NewStore(sqlDB)
	journalStore := journal.NewStore(sqlDB)

	const writers = 8
	const writesPerWriter = 10
	var wg sync.WaitGroup
	errCh := make(chan error, writers*writesPerWriter*2)

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < writesPerWriter; i++ {
				id := fmt.Sprintf("D-traffic-%d-%d", w, i)
				m := newMemory(id, memory.StatusCandidate, now.AddDate(0, 0, -1))
				if err := memStore.Create(ctx, m); err != nil {
					errCh <- fmt.Errorf("create %s: %w", id, err)
					continue
				}
				ev := events.NewCommandEvent("s-traffic", "p-traffic", "echo hi", 0, now)
				if err := journalStore.WriteEvent(ctx, ev); err != nil {
					errCh <- fmt.Errorf("write event for %s: %w", id, err)
				}
			}
		}(w)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			if _, err := Run(ctx, sqlDB, Options{EventsDays: 30, FailedEventsDays: 90, CandidateExpiryDays: 30}, now); err != nil {
				errCh <- fmt.Errorf("gc.Run: %w", err)
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent gc/traffic error: %v", err)
	}
}
