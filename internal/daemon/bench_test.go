// bench_test.go covers mom-5we.11 ("Performance benchmarks",
// MOM_IMPLEMENTATION_PLAN_v2.md §19/§39)'s "concurrent read/write" stage:
// alternating remember (write) and search (read) calls issued in parallel
// over a real Serve instance and Unix-socket client (TryContext), against a
// `memories` table pre-seeded to each §39 corpus size — the same real
// socket/Dispatch path TestServe_ConcurrentLoad (concurrency_test.go)
// proves correct under load, here measured for throughput/latency instead.
//
// Run:
//
//	go test ./internal/daemon/... -bench=. -benchmem -run=^$
package daemon

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"

	"mom/internal/db"
	"mom/internal/memory"
)

var benchCorpusSizes = []int{100, 1_000, 10_000, 100_000}

const (
	benchProjectID  = "bench-proj"
	benchQueryTerm  = "gizmoflux"
	benchDaemonUser = "bench-session"
)

// newBenchDB opens and migrates a fresh sqlite database under a benchmark
// temp dir, mirroring newTestDB (server_test.go) but typed for *testing.B.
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

// shortBenchSocketDir mirrors shortSocketDir (server_test.go) for
// *testing.B: a short temp dir so the resulting Unix socket path stays
// under sockaddr_un.sun_path's platform length limit.
func shortBenchSocketDir(b *testing.B) string {
	b.Helper()
	return b.TempDir()
}

// waitForSocketB mirrors waitForSocket (server_test.go) for *testing.B.
func waitForSocketB(b *testing.B, path string) {
	b.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("unix", path, 50*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	b.Fatalf("socket %s never became dialable", path)
}

// seedBenchMemories bulk-creates n filler memories plus one
// strongly-matching memory for benchQueryTerm, all scoped to
// benchProjectID, so concurrent search calls during the benchmark have real
// rows to find.
func seedBenchMemories(b *testing.B, sqlDB *sql.DB, n int) {
	b.Helper()
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	for i := 0; i < n; i++ {
		m := &memory.Memory{
			ID:        fmt.Sprintf("BENCH-%07d", i),
			Type:      memory.TypeDecision,
			Status:    memory.StatusVerified,
			ProjectID: sql.NullString{String: benchProjectID, Valid: true},
			Title:     fmt.Sprintf("filler memory %d for concurrent bench", i),
			Summary:   "generic filler content, not the search target",
		}
		if err := store.Create(ctx, m); err != nil {
			b.Fatalf("seedBenchMemories: create filler %d: %v", i, err)
		}
	}

	target := &memory.Memory{
		ID:        "BENCH-TARGET",
		Type:      memory.TypeDecision,
		Status:    memory.StatusVerified,
		ProjectID: sql.NullString{String: benchProjectID, Valid: true},
		Title:     benchQueryTerm + " " + benchQueryTerm + " " + benchQueryTerm,
		Summary:   benchQueryTerm + " summary",
	}
	if err := store.Create(ctx, target); err != nil {
		b.Fatalf("seedBenchMemories: create target: %v", err)
	}
}

// BenchmarkConcurrentReadWrite measures throughput of alternating
// remember/search calls issued concurrently (via b.RunParallel) over a real
// daemon socket, against a memories table pre-seeded to each §39 corpus
// size.
func BenchmarkConcurrentReadWrite(b *testing.B) {
	for _, n := range benchCorpusSizes {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			sqlDB := newBenchDB(b)
			seedBenchMemories(b, sqlDB, n)
			cfg := testConfig()

			socketPath := filepath.Join(shortBenchSocketDir(b), "mom.sock")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			serveErr := make(chan error, 1)
			go func() { serveErr <- Serve(ctx, socketPath, sqlDB, cfg) }()
			waitForSocketB(b, socketPath)

			b.ReportAllocs()
			b.ResetTimer()

			b.RunParallel(func(pb *testing.PB) {
				i := 0
				for pb.Next() {
					i++
					if i%2 == 0 {
						req := Request{
							Version: CurrentVersion,
							Action:  ActionRemember,
							Session: benchDaemonUser,
							Agent:   "claude",
							Remember: &RememberRequest{
								Type:      "learning",
								Title:     fmt.Sprintf("bench-write-%d-%d", n, i),
								Summary:   "benchmark concurrent write",
								ProjectID: benchProjectID,
							},
						}
						if resp, ok := TryContext(ctx, socketPath, req, 2*time.Second); !ok || resp.Error != nil {
							b.Errorf("remember: ok=%v resp.Error=%+v", ok, resp.Error)
						}
					} else {
						req := Request{
							Version: CurrentVersion,
							Action:  ActionSearch,
							Session: benchDaemonUser,
							Agent:   "claude",
							Prompt:  benchQueryTerm,
						}
						if resp, ok := TryContext(ctx, socketPath, req, 2*time.Second); !ok || resp.Error != nil {
							b.Errorf("search: ok=%v resp.Error=%+v", ok, resp.Error)
						}
					}
				}
			})

			b.StopTimer()
			cancel()
			select {
			case <-serveErr:
			case <-time.After(5 * time.Second):
				b.Fatal("Serve did not return within 5s of context cancellation")
			}
		})
	}
}
