// bench_test.go covers mom-5we.11 ("Performance benchmarks",
// MOM_IMPLEMENTATION_PLAN_v2.md §19/§39)'s "event insert" stage: WriteEvent
// against an `events` table already pre-seeded to each §39 corpus size, so
// a regression that makes insert cost grow with table size (a missing
// index, an accidental full scan) shows up as a benchmark delta rather
// than only in TestWriteEvent_LatencyGuard's single fixed-size assertion.
//
// Run:
//
//	go test ./internal/journal/... -bench=. -benchmem -run=^$
package journal

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"mom/internal/db"
	"mom/internal/events"
)

var benchCorpusSizes = []int{100, 1_000, 10_000, 100_000}

// newBenchDB opens and migrates a fresh sqlite database under a benchmark
// temp dir, mirroring newTestDB (journal_test.go) but typed for *testing.B.
func newBenchDB(b *testing.B) *sql.DB {
	b.Helper()

	path := fmt.Sprintf("%s/mom.db", b.TempDir())
	sqlDB, err := db.Open(path)
	if err != nil {
		b.Fatalf("db.Open(%q): %v", path, err)
	}
	b.Cleanup(func() { sqlDB.Close() })

	if err := db.Migrate(sqlDB, path); err != nil {
		b.Fatalf("db.Migrate: %v", err)
	}
	return sqlDB
}

// seedBenchEvents pre-populates the events table with n rows via WriteEvents
// (one batched transaction), so BenchmarkWriteEvent's timed loop measures
// single-insert cost against a table already at size n, not seeding cost.
func seedBenchEvents(b *testing.B, store *Store, n int) {
	b.Helper()
	now := time.Date(2026, 8, 24, 0, 0, 0, 0, time.UTC)

	const batchSize = 5000
	evs := make([]events.Event, 0, batchSize)
	for i := 0; i < n; i++ {
		evs = append(evs, events.NewCommandEvent(
			"bench-session", "bench-project", fmt.Sprintf("echo %d", i), 0, now))
		if len(evs) == batchSize {
			if err := store.WriteEvents(context.Background(), evs); err != nil {
				b.Fatalf("seedBenchEvents: WriteEvents: %v", err)
			}
			evs = evs[:0]
		}
	}
	if len(evs) > 0 {
		if err := store.WriteEvents(context.Background(), evs); err != nil {
			b.Fatalf("seedBenchEvents: WriteEvents (final batch): %v", err)
		}
	}
}

// BenchmarkWriteEvent measures Store.WriteEvent's single-insert cost
// against an events table pre-seeded to each §39 corpus size.
func BenchmarkWriteEvent(b *testing.B) {
	for _, n := range benchCorpusSizes {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			sqlDB := newBenchDB(b)
			store := NewStore(sqlDB)
			seedBenchEvents(b, store, n)
			now := time.Date(2026, 8, 24, 0, 0, 0, 0, time.UTC)

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ev := events.NewCommandEvent("bench-session", "bench-project", "echo bench", 0, now)
				if err := store.WriteEvent(context.Background(), ev); err != nil {
					b.Fatalf("WriteEvent: %v", err)
				}
			}
		})
	}
}
