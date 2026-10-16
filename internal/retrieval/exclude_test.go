// exclude_test.go covers mom-bbw.12's acceptance criterion: "Each excluded
// class provably absent from automatic retrieval; an unrelated query
// returns zero memories and empty context, not filler." Every test below
// exercises RetrieveEligible end to end against a real migrated sqlite db
// (matching the pattern in rank_test.go/search_test.go), and deliberately
// sets RankConfig.MinimumScore to 0 wherever a §13.1 hard-exclusion class is
// under test, so a pass proves the exclude.go defense-in-depth gate itself
// is doing the work — not a coincidentally-nonzero MinimumScore threshold.
package retrieval

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"mom/internal/memory"
)

// hardExcludeCfg is a RankConfig with MinimumScore deliberately at the
// degenerate 0 value. Rank's own `< MinimumScore` threshold would let a
// CompositeScore of exactly 0 through at this setting (0 is not < 0); only
// RetrieveEligible's additional gate can drop it. Using this config in every
// status/scope hard-exclusion test below proves the exclusion does not
// depend on the caller configuring a positive MinimumScore.
var hardExcludeCfg = RankConfig{MinimumScore: 0, MaxMemories: 10}

// --- (a)-(e): lifecycle status hard exclusions --------------------------

func TestRetrieveEligible_SupersededExcluded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	old := rankTestMemory("D001", "gadget gadget gadget gadget", "verified", "critical", now)
	if err := store.Create(ctx, old); err != nil {
		t.Fatalf("Create(D001): %v", err)
	}

	// Reach "superseded" the legitimate way: Supersede flips the old memory's
	// status to superseded as part of installing its replacement.
	replacement := rankTestMemory("D002", "unrelated replacement content", "verified", "high", now)
	if _, err := store.Supersede(ctx, "D001", replacement); err != nil {
		t.Fatalf("Supersede: %v", err)
	}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "gadget"}, RequestScope{}, now, hardExcludeCfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	for _, rr := range ranked {
		if rr.Memory.ID == "D001" {
			t.Fatalf("RetrieveEligible: superseded memory D001 must be excluded, got score %v", rr.CompositeScore)
		}
	}
}

func TestRetrieveEligible_DeprecatedExcluded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	m := rankTestMemory("D010", "gizmo gizmo gizmo gizmo", "verified", "critical", now)
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.TransitionStatus(ctx, "D010", memory.StatusDeprecated); err != nil {
		t.Fatalf("TransitionStatus(deprecated): %v", err)
	}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "gizmo"}, RequestScope{}, now, hardExcludeCfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 0 {
		t.Fatalf("RetrieveEligible: deprecated memory must be hard-excluded, got %+v", ranked)
	}
}

func TestRetrieveEligible_InvalidatedExcluded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	m := rankTestMemory("D020", "sprocket sprocket sprocket sprocket", "verified", "critical", now)
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.TransitionStatus(ctx, "D020", memory.StatusInvalidated); err != nil {
		t.Fatalf("TransitionStatus(invalidated): %v", err)
	}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "sprocket"}, RequestScope{}, now, hardExcludeCfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 0 {
		t.Fatalf("RetrieveEligible: invalidated memory must be hard-excluded, got %+v", ranked)
	}
}

func TestRetrieveEligible_CandidateExcluded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	// Candidate is the natural starting state of the lifecycle graph — no
	// transition needed to reach it legitimately.
	m := rankTestMemory("D030", "flange flange flange flange", "verified", "critical", now)
	m.Status = memory.StatusCandidate
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "flange"}, RequestScope{}, now, hardExcludeCfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 0 {
		t.Fatalf("RetrieveEligible: candidate memory must be hard-excluded, got %+v", ranked)
	}
}

func TestRetrieveEligible_DisputedExcluded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	m := rankTestMemory("D040", "widgetron widgetron widgetron widgetron", "verified", "critical", now)
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.TransitionStatus(ctx, "D040", memory.StatusDisputed); err != nil {
		t.Fatalf("TransitionStatus(disputed): %v", err)
	}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "widgetron"}, RequestScope{}, now, hardExcludeCfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 0 {
		t.Fatalf("RetrieveEligible: disputed memory must be hard-excluded, got %+v", ranked)
	}
}

// --- (f): wrong project --------------------------------------------------

func TestRetrieveEligible_WrongProjectExcluded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	m := rankTestMemory("D050", "doohickey doohickey doohickey doohickey", "verified", "critical", now)
	m.ProjectID = sql.NullString{String: "github.com/acme/project-alpha", Valid: true}
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	req := RequestScope{ProjectID: "github.com/acme/project-beta"}
	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "doohickey"}, req, now, hardExcludeCfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 0 {
		t.Fatalf("RetrieveEligible: project-alpha memory must be excluded from project-beta request, got %+v", ranked)
	}
}

// --- (g): wrong component under strict scope, plus a project-scope
// non-strictness companion -------------------------------------------------

func TestRetrieveEligible_WrongComponentExcluded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	m := rankTestMemory("D060", "thingamajig thingamajig thingamajig thingamajig", "verified", "critical", now)
	m.ProjectID = sql.NullString{String: "github.com/acme/project-alpha", Valid: true}
	m.Component = sql.NullString{String: "component-x", Valid: true}
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	t.Run("different component in request", func(t *testing.T) {
		req := RequestScope{ProjectID: "github.com/acme/project-alpha", Component: "component-y"}
		ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "thingamajig"}, req, now, hardExcludeCfg)
		if err != nil {
			t.Fatalf("RetrieveEligible: %v", err)
		}
		if len(ranked) != 0 {
			t.Fatalf("RetrieveEligible: component-x memory must be excluded from component-y request, got %+v", ranked)
		}
	})

	t.Run("no component in request", func(t *testing.T) {
		// §13.1 excludes "wrong component WHERE SCOPE IS STRICT" -- a
		// request naming no component at all isn't a strict, conflicting
		// scope, it's simply not asking about components. Nothing in
		// ordinary automatic-context/search ever populates
		// RequestScope.Component, so treating this as a hard exclusion
		// would make every component-scoped memory permanently
		// unreachable by ordinary project-level retrieval. It must still
		// surface, scored as an ordinary project-level match (ScopeScore's
		// projectOrgFallbackScore).
		req := RequestScope{ProjectID: "github.com/acme/project-alpha"}
		ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "thingamajig"}, req, now, hardExcludeCfg)
		if err != nil {
			t.Fatalf("RetrieveEligible: %v", err)
		}
		if len(ranked) != 1 || ranked[0].Memory.ID != "D060" {
			t.Fatalf("RetrieveEligible: component-x memory should surface (as a project-level match) for a component-less request, got %+v", ranked)
		}
	})
}

// TestRetrieveEligible_ProjectScopeNotOverlyStrictAboutComponent is the
// companion proving component-scoping isn't accidentally leaking into an
// unrelated dimension: a memory scoped only to a project (no component set)
// must still surface for a request that has *some* component set, as long
// as the project matches — project scope doesn't care about req.Component
// at all.
func TestRetrieveEligible_ProjectScopeNotOverlyStrictAboutComponent(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	m := rankTestMemory("D070", "contraption contraption contraption contraption", "verified", "critical", now)
	m.ProjectID = sql.NullString{String: "github.com/acme/project-alpha", Valid: true}
	// Deliberately no Component set: this memory is project-scoped, not
	// component-scoped.
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	req := RequestScope{ProjectID: "github.com/acme/project-alpha", Component: "component-z"}
	// A single-document corpus gives bm25/LexicalRelevance a vanishingly
	// small (but nonzero) value, so MinimumScore must stay at 0 here — this
	// test is about ScopeScore behavior, not the relevance threshold.
	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "contraption"}, req, now,
		RankConfig{MinimumScore: 0, MaxMemories: 10})
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 1 || ranked[0].Memory.ID != "D070" {
		t.Fatalf("RetrieveEligible: project-scoped memory should surface regardless of req.Component, got %+v", ranked)
	}
}

// --- (h): below minimum relevance ----------------------------------------

func TestRetrieveEligible_BelowMinimumRelevanceExcluded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	strong := rankTestMemory("D080", "flibbertigibbet flibbertigibbet flibbertigibbet", "verified", "critical", now)
	if err := store.Create(ctx, strong); err != nil {
		t.Fatalf("Create(D080): %v", err)
	}

	// Mentions the term only once amid unrelated filler, and is otherwise
	// unremarkable (low confidence/importance) — a genuinely weak match, not
	// hard-excluded by status or scope.
	weak := rankTestMemory("D081", "unrelated filler text", "low", "low", now)
	weak.Body = sql.NullString{String: "flibbertigibbet mentioned once here among unrelated filler content", Valid: true}
	if err := store.Create(ctx, weak); err != nil {
		t.Fatalf("Create(D081): %v", err)
	}

	req := RequestScope{}

	// Derive MinimumScore the same way rank_test.go does: strictly between
	// the weak and strong composite scores, so this doesn't hardcode a bm25
	// magic number.
	raw, err := Search(ctx, sqlDB, Query{Text: "flibbertigibbet"})
	if err != nil {
		t.Fatalf("Search (calibration): %v", err)
	}
	scoreByID := map[string]float64{}
	for _, r := range raw {
		scoreByID[r.Memory.ID] = score(r, req, now).CompositeScore
	}
	if scoreByID["D081"] >= scoreByID["D080"] {
		t.Fatalf("test setup invalid: expected D081's score (%v) < D080's (%v)", scoreByID["D081"], scoreByID["D080"])
	}
	minimumScore := (scoreByID["D081"] + scoreByID["D080"]) / 2

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "flibbertigibbet"}, req, now,
		RankConfig{MinimumScore: minimumScore, MaxMemories: 10})
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 1 || ranked[0].Memory.ID != "D080" {
		t.Fatalf("RetrieveEligible: expected only the strong match D080 to survive the relevance floor, got %+v", ranked)
	}
}

// --- (i): zero-result behavior (§13.2) ------------------------------------

func TestRetrieveEligible_ZeroResultsIsSuccessNotError(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	// A memory exists, but the query text shares no terms with it at all.
	m := rankTestMemory("D090", "completely different subject matter here", "verified", "critical", now)
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "zzznomatchzzz"}, RequestScope{}, now,
		RankConfig{MinimumScore: legacyMinimumScore, MaxMemories: 3})
	if err != nil {
		t.Fatalf("RetrieveEligible: want nil error for a zero-result query (§13.2: no context is a success), got %v", err)
	}
	if ranked == nil {
		t.Fatalf("RetrieveEligible: want a non-nil empty slice for zero results, got nil")
	}
	if len(ranked) != 0 {
		t.Fatalf("RetrieveEligible: want 0 results for an unrelated query, got %+v", ranked)
	}
}
