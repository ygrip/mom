// acceptance_scope_test.go is the mom-5we.2 acceptance checkpoint for
// MOM_IMPLEMENTATION_PLAN_v2.md §38.2 ("Scope isolation"): it deliberately
// overlaps with the narrower unit tests already in scope_test.go,
// rank_test.go, and exclude_test.go, which cover the same four properties
// as isolated function calls or two-fixture setups. This file adds only the
// coverage that was genuinely missing: end-to-end proofs, through
// RetrieveEligible (the real entrypoint), against real memories seeded via
// Store.Create across multiple real projects and components.
//
// Per property:
//
//  1. "project memories do not leak to unrelated projects" — already
//     covered end-to-end by exclude_test.go's
//     TestRetrieveEligible_WrongProjectExcluded, but only with two projects.
//     TestAcceptance_ProjectIsolationAcrossMultipleProjects below adds a
//     3-project fixture with identical, equally-relevant content in each,
//     proving isolation holds symmetrically and isn't an artifact of a
//     2-project setup.
//
//  2. "module memories rank above project memories" — scope_test.go's
//     TestScopeScore_ComponentOutranksProjectEndToEnd only compares
//     ScopeScore in isolation, as plain numbers. No existing test seeds real
//     component- and project-scoped memories and checks the actual returned
//     order. TestAcceptance_ComponentRanksAboveProjectEndToEnd fills that
//     gap.
//
//  3. "global memories require stronger relevance" — scope_test.go and
//     rank_test.go show global's scope multiplier is lower in isolation,
//     but nothing proves the practical consequence: that a global memory
//     needs stronger lexical relevance than a project memory to survive the
//     same threshold. TestAcceptance_GlobalRanksBelowProjectAtEqualRelevance
//     and TestAcceptance_GlobalNeedsStrongerRelevanceToClearThreshold below
//     fill that gap — the second is the actual behavioral claim, not just
//     an intermediate score comparison.
//
//  4. "wrong-scope memories are excluded" — already extensively covered
//     end-to-end by exclude_test.go (wrong project, wrong component with a
//     mismatched component and with no component in the request, plus a
//     companion proving project scope isn't over-strict about an unrelated
//     component dimension). No gap; nothing added here.
package retrieval

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"mom/internal/memory"
)

// --- (1) project isolation across 3+ real projects -------------------------

// TestAcceptance_ProjectIsolationAcrossMultipleProjects seeds three
// project-scoped memories with identical, equally-relevant content — so
// lexical relevance can't explain any difference in outcome — differing
// only in which of three real projects each belongs to. It then confirms,
// from each of the three projects' own request scope, that RetrieveEligible
// surfaces only that project's memory and never either of the other two.
// This closes the gap left by exclude_test.go's two-project wrong-project
// test: isolation holds across a genuinely multi-project fixture, not just
// a single other project.
func TestAcceptance_ProjectIsolationAcrossMultipleProjects(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	projects := map[string]string{
		"P001": "github.com/acme/alpha",
		"P002": "github.com/acme/beta",
		"P003": "github.com/acme/gamma",
	}
	for id, projectID := range projects {
		m := rankTestMemory(id, "phoenix phoenix phoenix", "verified", "critical", now)
		m.ProjectID = sql.NullString{String: projectID, Valid: true}
		if err := store.Create(ctx, m); err != nil {
			t.Fatalf("Create(%s): %v", id, err)
		}
	}

	cfg := RankConfig{MinimumScore: 0, MaxMemories: 10}

	cases := []struct {
		requestProject string
		wantID         string
	}{
		{"github.com/acme/alpha", "P001"},
		{"github.com/acme/beta", "P002"},
		{"github.com/acme/gamma", "P003"},
	}
	for _, tc := range cases {
		t.Run(tc.requestProject, func(t *testing.T) {
			req := RequestScope{ProjectID: tc.requestProject}
			ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "phoenix"}, req, now, cfg)
			if err != nil {
				t.Fatalf("RetrieveEligible: %v", err)
			}
			if len(ranked) != 1 || ranked[0].Memory.ID != tc.wantID {
				t.Fatalf("RetrieveEligible(project=%s): got %+v, want only %s (no leakage from the other two projects)",
					tc.requestProject, ranked, tc.wantID)
			}
		})
	}
}

// --- (2) component ranks above project, end to end --------------------------

// TestAcceptance_ComponentRanksAboveProjectEndToEnd seeds a component-scoped
// and a project-scoped memory with identical lexical content (so
// LexicalRelevance is equal for both) in the same real project, and
// confirms that RetrieveEligible actually returns the component-scoped
// memory first — not merely that ScopeScore, called directly, produces a
// higher number for it.
func TestAcceptance_ComponentRanksAboveProjectEndToEnd(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	component := rankTestMemory("C001", "gearbox gearbox gearbox", "verified", "critical", now)
	component.ProjectID = sql.NullString{String: "github.com/acme/widgets", Valid: true}
	component.Component = sql.NullString{String: "acme-drivetrain", Valid: true}
	if err := store.Create(ctx, component); err != nil {
		t.Fatalf("Create(C001): %v", err)
	}

	project := rankTestMemory("C002", "gearbox gearbox gearbox", "verified", "critical", now)
	project.ProjectID = sql.NullString{String: "github.com/acme/widgets", Valid: true}
	if err := store.Create(ctx, project); err != nil {
		t.Fatalf("Create(C002): %v", err)
	}

	req := RequestScope{ProjectID: "github.com/acme/widgets", Component: "acme-drivetrain"}
	cfg := RankConfig{MinimumScore: 0, MaxMemories: 10}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "gearbox"}, req, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 2 {
		t.Fatalf("RetrieveEligible: got %d results, want 2 (C001, C002): %+v", len(ranked), ranked)
	}
	if ranked[0].Memory.ID != "C001" || ranked[1].Memory.ID != "C002" {
		t.Fatalf("RetrieveEligible: got order %q, %q; want component-scoped C001 first, project-scoped C002 second",
			ranked[0].Memory.ID, ranked[1].Memory.ID)
	}
	if !(ranked[0].CompositeScore > ranked[1].CompositeScore) {
		t.Fatalf("RetrieveEligible: expected component score (%v) > project score (%v) at equal lexical relevance",
			ranked[0].CompositeScore, ranked[1].CompositeScore)
	}
}

// --- (3) global memories require stronger relevance --------------------------

// TestAcceptance_GlobalRanksBelowProjectAtEqualRelevance is the end-to-end
// analogue of scope_test.go's TestScopeScore_GlobalLowerThanMatchingProject:
// a project-scoped and a global-scoped memory with identical lexical
// content, seeded for real, confirm RetrieveEligible actually orders the
// project-scoped one first.
func TestAcceptance_GlobalRanksBelowProjectAtEqualRelevance(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	project := rankTestMemory("R001", "flywheel flywheel flywheel", "verified", "critical", now)
	project.ProjectID = sql.NullString{String: "github.com/beta/widgets", Valid: true}
	if err := store.Create(ctx, project); err != nil {
		t.Fatalf("Create(R001): %v", err)
	}

	global := rankTestMemory("R002", "flywheel flywheel flywheel", "verified", "critical", now)
	// Deliberately no scope fields set: R002 is global.
	if err := store.Create(ctx, global); err != nil {
		t.Fatalf("Create(R002): %v", err)
	}

	req := RequestScope{ProjectID: "github.com/beta/widgets"}
	cfg := RankConfig{MinimumScore: 0, MaxMemories: 10}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "flywheel"}, req, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 2 {
		t.Fatalf("RetrieveEligible: got %d results, want 2 (R001, R002): %+v", len(ranked), ranked)
	}
	if ranked[0].Memory.ID != "R001" || ranked[1].Memory.ID != "R002" {
		t.Fatalf("RetrieveEligible: got order %q, %q; want project-scoped R001 first, global-scoped R002 second",
			ranked[0].Memory.ID, ranked[1].Memory.ID)
	}
	if !(ranked[0].CompositeScore > ranked[1].CompositeScore) {
		t.Fatalf("RetrieveEligible: expected project score (%v) > global score (%v) at equal lexical relevance",
			ranked[0].CompositeScore, ranked[1].CompositeScore)
	}
}

// TestAcceptance_GlobalNeedsStrongerRelevanceToClearThreshold is the actual
// behavioral claim behind "global memories require stronger relevance": two
// memories with the SAME weak lexical relevance (the search term mentioned
// once amid unrelated filler, matching the weak-match pattern already used
// in exclude_test.go's TestRetrieveEligible_BelowMinimumRelevanceExcluded)
// differ only in scope — one project-scoped and matching the request, one
// global. With MinimumScore set strictly between their two composite
// scores, the project-scoped memory clears the threshold and the
// global-scoped one, despite identical lexical relevance, does not. This is
// the consequence the plan cares about, not merely a lower multiplier in
// isolation.
func TestAcceptance_GlobalNeedsStrongerRelevanceToClearThreshold(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	weakBody := sql.NullString{String: "cogwheel mentioned once here among unrelated filler content", Valid: true}

	project := rankTestMemory("W001", "unrelated filler text", "low", "low", now)
	project.Body = weakBody
	project.ProjectID = sql.NullString{String: "github.com/beta/widgets", Valid: true}
	if err := store.Create(ctx, project); err != nil {
		t.Fatalf("Create(W001): %v", err)
	}

	global := rankTestMemory("W002", "unrelated filler text", "low", "low", now)
	global.Body = weakBody
	// Deliberately no scope fields set: W002 is global.
	if err := store.Create(ctx, global); err != nil {
		t.Fatalf("Create(W002): %v", err)
	}

	req := RequestScope{ProjectID: "github.com/beta/widgets"}

	// Derive MinimumScore the same way exclude_test.go/rank_test.go do:
	// strictly between the two real composite scores, so this doesn't
	// hardcode a bm25 magic number and instead only assumes the intended
	// relative ordering (project > global at equal lexical relevance) holds.
	raw, err := Search(ctx, sqlDB, Query{Text: "cogwheel"})
	if err != nil {
		t.Fatalf("Search (calibration): %v", err)
	}
	scoreByID := map[string]float64{}
	for _, r := range raw {
		scoreByID[r.Memory.ID] = score(r, req, now).CompositeScore
	}
	if scoreByID["W002"] >= scoreByID["W001"] {
		t.Fatalf("test setup invalid: expected global W002's score (%v) < project W001's (%v) at equal lexical relevance",
			scoreByID["W002"], scoreByID["W001"])
	}
	minimumScore := (scoreByID["W002"] + scoreByID["W001"]) / 2

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "cogwheel"}, req, now,
		RankConfig{MinimumScore: minimumScore, MaxMemories: 10})
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 1 || ranked[0].Memory.ID != "W001" {
		t.Fatalf("RetrieveEligible: expected only the project-scoped weak match W001 to clear the threshold (global W002 needed stronger relevance it didn't have), got %+v", ranked)
	}
}
