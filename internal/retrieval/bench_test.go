// bench_test.go covers mom-5we.11 ("Performance benchmarks",
// MOM_IMPLEMENTATION_PLAN_v2.md §19/§39): repeatable Go benchmarks for the
// retrieval pipeline's three named stages (FTS query, scope filtering,
// ranking) plus context rendering, at corpus sizes 100/1k/10k/100k
// memories, so a regression in query cost, scoring cost, or rendering cost
// shows up as a benchmark delta rather than only as a flaky latency
// assertion in a correctness test (see regression_scale_test.go's
// scaleLatencyGuard doc for why that test intentionally does NOT try to be
// this).
//
// Run:
//
//	go test ./internal/retrieval/... -bench=. -benchmem -run=^$
//
// Compare two runs for regressions with benchstat:
//
//	go test ./internal/retrieval/... -bench=. -benchmem -count=5 -run=^$ > old.txt
//	# ...make a change...
//	go test ./internal/retrieval/... -bench=. -benchmem -count=5 -run=^$ > new.txt
//	benchstat old.txt new.txt
package retrieval

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"testing"
	"time"

	"mom/internal/db"
	"mom/internal/memory"
)

// benchCorpusSizes are the four data sizes §39 asks every benchmark to be
// measured at.
var benchCorpusSizes = []int{100, 1_000, 10_000, 100_000}

// newBenchDB opens and migrates a fresh sqlite database under a benchmark
// temp dir, mirroring newTestDB (search_test.go) but typed for *testing.B
// (whose TempDir/Cleanup/Fatalf are not assignable to the *testing.T
// parameter newTestDB declares).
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

// benchFillerMemory builds one templated corpus row for benchmark seeding.
// It reuses fillerMemory's exact shape (regression_scale_test.go) so
// benchmark data matches the scale-regression test's corpus rather than
// inventing a second generator, but spreads rows across a single project
// (benchProjectID) since these benchmarks measure per-stage cost, not
// cross-project isolation (regression_scale_test.go already owns that).
const benchProjectID = "bench-proj"

func benchFillerMemory(i int, now time.Time) *memory.Memory {
	m := fillerMemory(0, i, now)
	m.ID = fmt.Sprintf("BENCH-%07d", i)
	m.ProjectID = sql.NullString{String: benchProjectID, Valid: true}
	return m
}

// seedBenchCorpus bulk-inserts n filler memories plus one specifically
// asserted, strongly-matching memory for benchQueryTerm, and returns the
// asserted memory's id.
const benchQueryTerm = "gizmoflux"

func seedBenchCorpus(b *testing.B, sqlDB *sql.DB, n int) {
	b.Helper()
	now := time.Date(2026, 8, 24, 0, 0, 0, 0, time.UTC)

	filler := make([]*memory.Memory, 0, n)
	for i := 0; i < n; i++ {
		filler = append(filler, benchFillerMemory(i, now))
	}
	bulkInsertFillerB(b, sqlDB, filler)

	target := rankTestMemory("BENCH-TARGET", benchQueryTerm+" "+benchQueryTerm+" "+benchQueryTerm, "verified", "critical", now)
	target.ProjectID = sql.NullString{String: benchProjectID, Valid: true}
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), target); err != nil {
		b.Fatalf("seedBenchCorpus: create target memory: %v", err)
	}
}

// bulkInsertFillerB is bulkInsertFiller (regression_scale_test.go) adapted
// for *testing.B — same single-transaction bulk insert, just without the
// *testing.T-typed helper calls.
func bulkInsertFillerB(b *testing.B, sqlDB *sql.DB, memories []*memory.Memory) {
	b.Helper()
	ctx := context.Background()

	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		b.Fatalf("bulkInsertFillerB: begin transaction: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO memories (
			id, type, status, project_id, organization, component,
			workstream_id, title, summary, body, confidence, importance,
			supersedes_id, created_at, updated_at, last_used_at,
			successful_uses, harmful_uses
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("bulkInsertFillerB: prepare insert: %v", err)
	}
	defer stmt.Close()

	for _, m := range memories {
		if _, err := stmt.ExecContext(ctx,
			m.ID, string(m.Type), string(m.Status), m.ProjectID, m.Organization,
			m.Component, m.WorkstreamID, m.Title, m.Summary, m.Body, m.Confidence,
			m.Importance, m.SupersedesID, m.CreatedAt, m.UpdatedAt, m.LastUsedAt,
			m.SuccessfulUses, m.HarmfulUses,
		); err != nil {
			b.Fatalf("bulkInsertFillerB: insert %q: %v", m.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		b.Fatalf("bulkInsertFillerB: commit: %v", err)
	}
}

// BenchmarkFTSQuery measures internal/retrieval.Search alone (the FTS5
// query plus row hydration), at each §39 corpus size.
func BenchmarkFTSQuery(b *testing.B) {
	for _, n := range benchCorpusSizes {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			sqlDB := newBenchDB(b)
			seedBenchCorpus(b, sqlDB, n)
			q := Query{Text: benchQueryTerm, ProjectID: strPtr(benchProjectID)}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := Search(context.Background(), sqlDB, q); err != nil {
					b.Fatalf("Search: %v", err)
				}
			}
		})
	}
}

// BenchmarkScopeFiltering measures ScopeScore's per-result cost in
// isolation, applied over a Search result set fetched once per size
// outside the timed loop, so this benchmark isolates scoring cost from
// query cost.
func BenchmarkScopeFiltering(b *testing.B) {
	for _, n := range benchCorpusSizes {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			sqlDB := newBenchDB(b)
			seedBenchCorpus(b, sqlDB, n)
			q := Query{Text: benchQueryTerm, ProjectID: strPtr(benchProjectID)}
			results, err := Search(context.Background(), sqlDB, q)
			if err != nil {
				b.Fatalf("Search (setup): %v", err)
			}
			req := RequestScope{ProjectID: benchProjectID}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, r := range results {
					_ = ScopeScore(r.Memory, req)
				}
			}
		})
	}
}

// BenchmarkRanking measures the §13 composite scoring + sort step (score
// plus sort.SliceStable, Rank's own logic minus its internal Search call)
// over a Search result set fetched once per size outside the timed loop,
// so this benchmark isolates ranking cost from query cost.
func BenchmarkRanking(b *testing.B) {
	for _, n := range benchCorpusSizes {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			sqlDB := newBenchDB(b)
			seedBenchCorpus(b, sqlDB, n)
			q := Query{Text: benchQueryTerm, ProjectID: strPtr(benchProjectID)}
			results, err := Search(context.Background(), sqlDB, q)
			if err != nil {
				b.Fatalf("Search (setup): %v", err)
			}
			req := RequestScope{ProjectID: benchProjectID}
			now := time.Date(2026, 8, 24, 0, 0, 0, 0, time.UTC)
			cfg := RankConfig{MinimumScore: 0, MaxMemories: 3}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rankResultSet(results, req, now, cfg)
			}
		})
	}
}

// BenchmarkContextRendering measures Render over a fixed, already-ranked
// result set (independent of corpus size — Render's cost is a function of
// how many ranked results it renders, which cfg.MaxMemories already caps,
// not of the corpus searched to produce them). Benchmarked once at the
// realistic cfg.MaxMemories=3 result-set size used throughout this file's
// other benchmarks.
func BenchmarkContextRendering(b *testing.B) {
	sqlDB := newBenchDB(b)
	seedBenchCorpus(b, sqlDB, 1_000)
	q := Query{Text: benchQueryTerm, ProjectID: strPtr(benchProjectID)}
	req := RequestScope{ProjectID: benchProjectID}
	now := time.Date(2026, 8, 24, 0, 0, 0, 0, time.UTC)
	cfg := RankConfig{MinimumScore: 0, MaxMemories: 3}

	ranked, err := Rank(context.Background(), sqlDB, q, req, now, cfg)
	if err != nil {
		b.Fatalf("Rank (setup): %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Render(ranked, 200, 500)
	}
}

// rankResultSet replicates Rank's scoring+sort+truncate steps (rank.go)
// over an already-fetched result set, letting BenchmarkRanking time that
// work without re-running Search on every b.N iteration.
func rankResultSet(results []Result, req RequestScope, now time.Time, cfg RankConfig) []RankedResult {
	ranked := make([]RankedResult, 0, len(results))
	for _, r := range results {
		rr := score(r, req, now)
		if rr.CompositeScore < cfg.MinimumScore {
			continue
		}
		ranked = append(ranked, rr)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].CompositeScore != ranked[j].CompositeScore {
			return ranked[i].CompositeScore > ranked[j].CompositeScore
		}
		return ranked[i].Memory.ID < ranked[j].Memory.ID
	})
	if cfg.MaxMemories > 0 && len(ranked) > cfg.MaxMemories {
		ranked = ranked[:cfg.MaxMemories]
	}
	return ranked
}

func strPtr(s string) *string { return &s }
