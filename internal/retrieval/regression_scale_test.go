// regression_scale_test.go covers mom-5we.10 ("Regression: scale",
// MOM_IMPLEMENTATION_PLAN_v2.md §38.10). §38.10's critical test: given
// 1000+ memories across 50+ projects, with an agent working inside exactly
// one project, four properties must hold simultaneously:
//
//   - irrelevant projects do not leak into that project's retrieval results;
//   - retrieval stays within a latency target;
//   - context (rendered output) remains below the hard token budget;
//   - zero-result behavior still works correctly.
//
// This file exercises the real, already-unit-tested pipeline
// (memory.Store.Create / a bulk-insert seeding shortcut -> a real migrated
// sqlite db -> RetrieveEligible -> Render) at that scale, rather than
// re-proving any individual factor's correctness in isolation — that
// coverage already exists in search_test.go, rank_test.go, exclude_test.go,
// render_test.go, and the acceptance_*_test.go files. What's new here is
// scale: 50+ distinct project_ids and 1000+ memory rows in the same
// database, to catch a regression (e.g. an accidental full table scan, a
// missing index, or scope filtering that only works by accident on a small
// fixture) that unit-level tests at a handful of rows cannot surface.
package retrieval

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"mom/internal/memory"
)

// --- corpus shape ----------------------------------------------------------

const (
	// scaleNumProjects and scaleMemoriesPerProject are sized so the seeded
	// corpus clears §38.10's "1000+ memories across 50+ projects" bar with
	// headroom (55*20 = 1,100 filler rows, plus two specifically-asserted
	// memories created below), not just barely at the boundary.
	scaleNumProjects        = 55
	scaleMemoriesPerProject = 20

	// scaleTargetProjectIdx/scaleOtherProjectIdx pick the "agent's current
	// project" and a distinct "irrelevant project" out of the 55 seeded
	// projects for the cross-project-leak assertion.
	scaleTargetProjectIdx = 7
	scaleOtherProjectIdx  = 33

	// scaleSharedTerm is the query text used for the main assertions. It is
	// deliberately planted (see seedScaleCorpus) in a memory in BOTH the
	// target project and the "other" project, so the leak-prevention
	// assertion is a genuine isolation check — the query really does match
	// content in more than one project — not an artifact of the term
	// happening to be unique to the target project.
	scaleSharedTerm = "gizmoflux"
)

// scaleFillerStatuses is the 20-long repeating lifecycle-status pattern
// applied across each project's filler memories: mostly active/verified
// (memory.Status.AutomaticRetrievalEligible == true), with a deliberate
// minority of every non-eligible status mixed in, so this test's corpus
// exercises §13.1 hard exclusion at scale too — not only project isolation.
var scaleFillerStatuses = [scaleMemoriesPerProject]memory.Status{
	memory.StatusActive, memory.StatusVerified, memory.StatusActive, memory.StatusVerified,
	memory.StatusCandidate, memory.StatusActive, memory.StatusVerified, memory.StatusActive,
	memory.StatusSuperseded, memory.StatusVerified, memory.StatusActive, memory.StatusVerified,
	memory.StatusDeprecated, memory.StatusActive, memory.StatusVerified, memory.StatusActive,
	memory.StatusInvalidated, memory.StatusVerified, memory.StatusActive, memory.StatusDisputed,
}

// scaleTypes/scaleImportances/scaleConfidences cycle every recognized
// MemoryType/Importance/Confidence label across the filler corpus so it
// isn't trivially uniform.
var scaleTypes = [...]memory.MemoryType{
	memory.TypeDecision, memory.TypeConstraint, memory.TypeLearning, memory.TypeAntiPattern,
	memory.TypeConvention, memory.TypeRejectedApproach, memory.TypeWorkstreamState,
}

var scaleImportances = [...]string{"low", "medium", "high", "critical"}

var scaleConfidences = [...]string{"verified", "high", "medium", "low", ""}

// scaleSharedWords is generic filler vocabulary reused across every
// project's memories, so a project-targeted query faces real lexical
// competition from the rest of the corpus rather than matching only because
// everything else happens to be unrelated gibberish.
var scaleSharedWords = [...]string{
	"service", "pipeline", "deployment", "configuration", "release",
	"module", "workflow", "integration", "endpoint", "schema",
}

func scaleProjectID(p int) string {
	return fmt.Sprintf("github.com/acme/proj-%02d", p)
}

// fillerMemory builds one templated, non-asserted corpus memory for project
// index p, item index i: shared generic vocabulary (real FTS competition)
// plus a project-and-item-specific unique marker (so a query for the
// project-specific asserted content cannot accidentally match another
// project's filler).
func fillerMemory(p, i int, now time.Time) *memory.Memory {
	projectID := scaleProjectID(p)
	w1 := scaleSharedWords[i%len(scaleSharedWords)]
	w2 := scaleSharedWords[(i+3)%len(scaleSharedWords)]
	w3 := scaleSharedWords[(i+5)%len(scaleSharedWords)]
	marker := fmt.Sprintf("marker-%02d-%03d", p, i)
	confidence := scaleConfidences[i%len(scaleConfidences)]

	return &memory.Memory{
		ID:         fmt.Sprintf("SC-%02d-%03d", p, i),
		Type:       scaleTypes[i%len(scaleTypes)],
		Status:     scaleFillerStatuses[i%len(scaleFillerStatuses)],
		ProjectID:  sql.NullString{String: projectID, Valid: true},
		Title:      fmt.Sprintf("%s %s update for %s", w1, w2, projectID),
		Summary:    fmt.Sprintf("Notes on %s and %s changes, tag %s", w2, w3, marker),
		Body:       sql.NullString{String: fmt.Sprintf("Detailed %s log entry %s", w1, marker), Valid: true},
		Confidence: sql.NullString{String: confidence, Valid: confidence != ""},
		Importance: sql.NullString{String: scaleImportances[i%len(scaleImportances)], Valid: true},
		CreatedAt:  now,
		UpdatedAt:  now,
		LastUsedAt: sql.NullTime{Time: now, Valid: true},
	}
}

// bulkInsertFiller inserts memories directly via SQL inside a single shared
// transaction, bypassing memory.Store.Create's one-transaction-per-call
// behavior. This is a local test-only performance shortcut (not new
// production API): the rows seeded this way are undifferentiated filler
// with no tags/evidence, so Store.Create's tag/evidence handling and
// per-call validation buy nothing here, while doing 1,000+ inserts inside
// one transaction keeps this test's SETUP phase fast — the thing actually
// being measured is RetrieveEligible's latency, not seed time. The
// memories_fts triggers (internal/db/migrations/0003_memories_fts.sql)
// still fire per row exactly as they would under Store.Create, since they
// are AFTER INSERT triggers on the memories table itself rather than
// something Store.Create adds — so FTS indexing is exercised identically
// either way. The INSERT statement mirrors memory.insertMemoryTx's
// memories-table insert field-for-field.
func bulkInsertFiller(t *testing.T, sqlDB *sql.DB, memories []*memory.Memory) {
	t.Helper()
	ctx := context.Background()

	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("bulkInsertFiller: begin transaction: %v", err)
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
		t.Fatalf("bulkInsertFiller: prepare insert: %v", err)
	}
	defer stmt.Close()

	for _, m := range memories {
		if _, err := stmt.ExecContext(ctx,
			m.ID, string(m.Type), string(m.Status), m.ProjectID, m.Organization,
			m.Component, m.WorkstreamID, m.Title, m.Summary, m.Body, m.Confidence,
			m.Importance, m.SupersedesID, m.CreatedAt, m.UpdatedAt, m.LastUsedAt,
			m.SuccessfulUses, m.HarmfulUses,
		); err != nil {
			t.Fatalf("bulkInsertFiller: insert %q: %v", m.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		t.Fatalf("bulkInsertFiller: commit: %v", err)
	}
}

// seedScaleCorpus seeds sqlDB with scaleNumProjects projects of
// scaleMemoriesPerProject templated filler memories each (bulk-inserted via
// bulkInsertFiller), plus two specifically-asserted memories created
// through the real memory.Store.Create path: one scoped to the target
// project and one scoped to a different ("other") project, both containing
// scaleSharedTerm repeated for a strong, unambiguous lexical match. It
// returns the target project id and the other project id.
func seedScaleCorpus(t *testing.T, sqlDB *sql.DB, now time.Time) (targetProjectID, otherProjectID string) {
	t.Helper()

	filler := make([]*memory.Memory, 0, scaleNumProjects*scaleMemoriesPerProject)
	for p := 0; p < scaleNumProjects; p++ {
		for i := 0; i < scaleMemoriesPerProject; i++ {
			filler = append(filler, fillerMemory(p, i, now))
		}
	}
	bulkInsertFiller(t, sqlDB, filler)

	targetProjectID = scaleProjectID(scaleTargetProjectIdx)
	otherProjectID = scaleProjectID(scaleOtherProjectIdx)

	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	sharedTermTitle := scaleSharedTerm + " " + scaleSharedTerm + " " + scaleSharedTerm +
		" " + scaleSharedTerm + " " + scaleSharedTerm

	target := rankTestMemory("SCALE-TARGET", sharedTermTitle, "verified", "critical", now)
	target.ProjectID = sql.NullString{String: targetProjectID, Valid: true}
	if err := store.Create(ctx, target); err != nil {
		t.Fatalf("seedScaleCorpus: create target-project memory: %v", err)
	}

	other := rankTestMemory("SCALE-OTHER", sharedTermTitle, "verified", "critical", now)
	other.ProjectID = sql.NullString{String: otherProjectID, Valid: true}
	if err := store.Create(ctx, other); err != nil {
		t.Fatalf("seedScaleCorpus: create other-project memory: %v", err)
	}

	return targetProjectID, otherProjectID
}

// scaleLatencyGuard is this test's retrieval latency bound.
//
// §19 ("Performance targets") lists "normal retrieval < 20 ms" but
// explicitly frames it as "a target to benchmark, not a claim." Asserting
// the literal 20ms figure here would make this a flaky correctness test at
// the mercy of CI machine load, GC pauses, and modernc.org/sqlite's
// pure-Go (non-cgo) driver overhead — none of which this test intends to
// characterize; that is mom-5we.11's ("Performance benchmarks") job via
// proper Go benchmarks, not a pass/fail unit test. Instead this test uses a
// generous regression guard, two orders of magnitude looser than the 20ms
// target: comfortably clear of CI variance, while still failing loudly on
// an actual regression (e.g. a missing index, an accidental full table
// scan, or an O(n^2) blowup) that would blow past it by a wide margin even
// at this test's ~1,100-row scale.
const scaleLatencyGuard = 500 * time.Millisecond

// TestRegressionScale is the mom-5we.10 / §38.10 scale regression test: at
// 1000+ memories across 50+ projects, with an agent scoped to exactly one
// project, all four §38.10 properties must hold together.
func TestRegressionScale(t *testing.T) {
	sqlDB := newTestDB(t)
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	seedStart := time.Now()
	targetProjectID, otherProjectID := seedScaleCorpus(t, sqlDB, now)
	seedElapsed := time.Since(seedStart)

	var total int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&total); err != nil {
		t.Fatalf("count seeded memories: %v", err)
	}
	if total < 1000 {
		t.Fatalf("test setup invalid: seeded only %d memories, want 1000+ per §38.10", total)
	}
	if scaleNumProjects < 50 {
		t.Fatalf("test setup invalid: scaleNumProjects = %d, want 50+ per §38.10", scaleNumProjects)
	}
	t.Logf("scale regression: seeded %d memories across %d projects in %s",
		total, scaleNumProjects, seedElapsed)

	req := RequestScope{ProjectID: targetProjectID}
	// Standard config values, matching internal/config.DefaultConfig's
	// Context defaults (TargetTokens 200 / MaxTokens 500 / MaxMemories 3 /
	// MinimumScore 0.55, mom's pre-0.25 default). Hardcoded here rather than importing
	// internal/config, matching this package's existing convention (see
	// rank.go's RankConfig doc) of keeping internal/retrieval's only
	// dependency on memory's pure types.
	const (
		minimumScore  = legacyMinimumScore
		maxMemories   = 3
		targetTokens  = 200
		hardMaxTokens = 500
	)
	cfg := RankConfig{MinimumScore: minimumScore, MaxMemories: maxMemories}

	// Sanity check on the corpus itself: scaleSharedTerm must genuinely
	// match content in a DIFFERENT project too, or the leak-prevention
	// assertion below would be vacuous.
	otherRaw, err := Search(context.Background(), sqlDB,
		Query{Text: scaleSharedTerm, ProjectID: &otherProjectID})
	if err != nil {
		t.Fatalf("Search (corpus sanity check for other project): %v", err)
	}
	if len(otherRaw) == 0 {
		t.Fatalf("test setup invalid: expected %q to also match content in project %q, found none",
			scaleSharedTerm, otherProjectID)
	}

	start := time.Now()
	ranked, err := RetrieveEligible(context.Background(), sqlDB, Query{Text: scaleSharedTerm}, req, now, cfg)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	t.Logf("scale regression: RetrieveEligible over %d memories / %d projects took %s",
		total, scaleNumProjects, elapsed)

	// --- property 1: irrelevant projects do not leak ---
	if len(ranked) == 0 {
		t.Fatalf("test setup invalid: expected at least one eligible result for %q in project %q, got none",
			scaleSharedTerm, targetProjectID)
	}
	for _, rr := range ranked {
		if !rr.Memory.ProjectID.Valid || rr.Memory.ProjectID.String != targetProjectID {
			t.Fatalf("RetrieveEligible leaked a result outside project %q: memory %q has project_id %+v",
				targetProjectID, rr.Memory.ID, rr.Memory.ProjectID)
		}
		// Bonus check (not itself a §38.10 property, but cheap given the
		// corpus already mixes eligible/non-eligible statuses at scale):
		// hard exclusion by lifecycle status must still hold at this size.
		if !rr.Memory.Status.AutomaticRetrievalEligible() {
			t.Fatalf("RetrieveEligible returned memory %q with non-automatic-retrieval-eligible status %q at scale",
				rr.Memory.ID, rr.Memory.Status)
		}
	}

	// --- property 2: retrieval stays within the latency guard ---
	if elapsed > scaleLatencyGuard {
		t.Fatalf("RetrieveEligible took %s at %d memories / %d projects, want <= %s (see scaleLatencyGuard doc)",
			elapsed, total, scaleNumProjects, scaleLatencyGuard)
	}

	// --- property 3: rendered context stays under the hard token budget ---
	rendered := Render(ranked, targetTokens, hardMaxTokens)
	if got := estimateTokens(rendered); got > hardMaxTokens {
		t.Fatalf("Render output estimated at %d tokens, want <= hardMaxTokens %d", got, hardMaxTokens)
	}

	// --- property 4: zero-result behavior still works at scale ---
	zeroStart := time.Now()
	zero, err := RetrieveEligible(context.Background(), sqlDB,
		Query{Text: "qzxnomatchtoken999"}, req, now, cfg)
	zeroElapsed := time.Since(zeroStart)
	if err != nil {
		t.Fatalf("RetrieveEligible (zero-result query): want nil error, got %v", err)
	}
	if len(zero) != 0 {
		t.Fatalf("RetrieveEligible (zero-result query): want 0 results, got %d: %+v", len(zero), zero)
	}
	if got := Render(zero, targetTokens, hardMaxTokens); got != "" {
		t.Fatalf("Render(zero-result query): want empty string, got %q", got)
	}
	t.Logf("scale regression: zero-result RetrieveEligible over %d memories took %s", total, zeroElapsed)
}
