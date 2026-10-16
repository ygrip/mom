// bench_test.go covers mom-5we.11 ("Performance benchmarks",
// MOM_IMPLEMENTATION_PLAN_v2.md §19/§39)'s "recovery import" stage: Import
// over a recovery directory holding each §39 data size's worth of pending
// *.jsonl files, one event per file (WriteEvent's one-file-per-call design,
// see recovery.go's doc comment).
//
// Import is consuming (it deletes each file it successfully imports), so
// every b.N iteration reseeds a fresh set of n files before Import runs,
// with reseeding excluded from the timed portion via b.StopTimer/
// b.StartTimer.
//
// Run:
//
//	go test ./internal/recovery/... -bench=. -benchmem -run=^$
//
// 100k-file sizes are slow to seed (one os.Create per event) — use a small
// -benchtime (e.g. -benchtime=3x) rather than the default when exercising
// the larger sizes.
package recovery

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"mom/internal/db"
)

var benchCorpusSizes = []int{100, 1_000, 10_000, 100_000}

// newBenchDB opens and migrates a fresh sqlite database under a benchmark
// temp dir, mirroring newTestDB (recovery_test.go) but typed for
// *testing.B.
func newBenchDB(b *testing.B) *sql.DB {
	b.Helper()

	path := filepath.Join(b.TempDir(), "mom.db")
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

// seedBenchRecoveryFiles writes n fresh recovery files under dir, one
// WriteEvent call per file (matching real usage — a hook that failed to
// reach the daemon writes exactly one file per invocation).
func seedBenchRecoveryFiles(b *testing.B, dir string, n int) {
	b.Helper()
	for i := 0; i < n; i++ {
		ev := testEvent(fmt.Sprintf("bench-session-%d", i))
		if err := WriteEvent(dir, ev); err != nil {
			b.Fatalf("seedBenchRecoveryFiles: WriteEvent: %v", err)
		}
	}
}

// BenchmarkImport measures Import's cost over a recovery directory holding
// each §39 corpus size's worth of pending files.
func BenchmarkImport(b *testing.B) {
	for _, n := range benchCorpusSizes {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			sqlDB := newBenchDB(b)
			ctx := b.Context()

			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				dir := b.TempDir()
				seedBenchRecoveryFiles(b, dir, n)
				b.StartTimer()

				imported, err := Import(ctx, sqlDB, dir)
				if err != nil {
					b.Fatalf("Import: %v", err)
				}
				if imported != n {
					b.Fatalf("Import: imported %d files, want %d", imported, n)
				}
			}
		})
	}
}
