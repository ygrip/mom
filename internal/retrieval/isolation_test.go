// isolation_test.go proves, end to end through the real retrieval entry
// points against real seeded rows, the two guarantees a memory consumer is
// owed and that the real database showed being broken:
//
//   - Project isolation: a memory that names a project is returned only for
//     that project (the caller's own, or the one it explicitly asked for),
//     never through a shared organization. Reproduced live: `mom context`
//     in github.com/sample-org/project-alpha injected a memory from
//     github.com/sample-org/project-beta because both belong to sample-org,
//     and `mom context` in a github.com-personal/ygrip/pi-jar checkout
//     injected one from another ygrip project.
//
//   - The relevance floor: a memory whose final score is below the
//     configured minimum is neither injected as context nor returned by a
//     default search.
package retrieval

import (
	"context"
	"database/sql"
	"sort"
	"testing"
	"time"

	"mom/internal/memory"
)

var isolationNow = time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)

// seedIsolationCorpus stores five equally relevant memories that differ only
// in scope, so no outcome below can be explained by lexical relevance.
//
//	ISO-LEAK     project-beta + component  -- the reproduced leak
//	ISO-OTHER    project-beta, plain
//	ISO-OWN      project-alpha (the caller's project)
//	ISO-ORG      sample-org only, no project
//	ISO-GLOBAL   no project, no organization
func seedIsolationCorpus(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	scoped := func(id, projectID, org, component string) {
		t.Helper()
		m := rankTestMemory(id, "sonar issue convention", "", "", isolationNow)
		m.Status = memory.StatusVerified
		if projectID != "" {
			m.ProjectID = sql.NullString{String: projectID, Valid: true}
		}
		if org != "" {
			m.Organization = sql.NullString{String: org, Valid: true}
		}
		if component != "" {
			m.Component = sql.NullString{String: component, Valid: true}
		}
		if err := store.Create(ctx, m); err != nil {
			t.Fatalf("Create(%s): %v", id, err)
		}
	}

	scoped("ISO-LEAK", isoOtherProject, isoOrg, "project-beta-helper")
	scoped("ISO-OTHER", isoOtherProject, isoOrg, "")
	scoped("ISO-OWN", isoOwnProject, isoOrg, "")
	scoped("ISO-ORG", "", isoOrg, "")
	scoped("ISO-GLOBAL", "", "", "")
}

func rankedIDs(ranked []RankedResult) []string {
	ids := make([]string, len(ranked))
	for i, r := range ranked {
		ids[i] = r.Memory.ID
	}
	sort.Strings(ids)
	return ids
}

func equalIDs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestRetrieveEligible_DefaultScope_ExcludesOtherProjectOfSameOrganization
// is the headline regression: the caller's default scope (its own project
// plus its organization) reaches its own project, the organization-only
// memory, and global memory -- and nothing from project-beta.
func TestRetrieveEligible_DefaultScope_ExcludesOtherProjectOfSameOrganization(t *testing.T) {
	sqlDB := newTestDB(t)
	seedIsolationCorpus(t, sqlDB)

	req := RequestScope{ProjectID: isoOwnProject, Organization: isoOrg}
	// The real default floor (config.DefaultConfig: 0.25), at which the leak
	// was scoring 0.2788 and so was injected.
	cfg := RankConfig{MinimumScore: currentMinimumScore, MaxMemories: 10}

	ranked, err := RetrieveEligible(context.Background(), sqlDB, Query{Text: "sonar issue convention"}, req, isolationNow, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}

	want := []string{"ISO-GLOBAL", "ISO-ORG", "ISO-OWN"}
	if got := rankedIDs(ranked); !equalIDs(got, want) {
		t.Fatalf("default scope returned %v, want exactly %v (nothing from %s)", got, want, isoOtherProject)
	}
}

func TestSearchWithStatus_DefaultScope_ExcludesOtherProjectOfSameOrganization(t *testing.T) {
	sqlDB := newTestDB(t)
	seedIsolationCorpus(t, sqlDB)

	req := RequestScope{ProjectID: isoOwnProject, Organization: isoOrg}
	cfg := RankConfig{MinimumScore: currentMinimumScore, MaxMemories: 10}
	want := []string{"ISO-GLOBAL", "ISO-ORG", "ISO-OWN"}

	for _, filter := range []StatusFilter{StatusFilterLatest, StatusFilterAll} {
		t.Run(string(filter), func(t *testing.T) {
			ranked, err := SearchWithStatus(context.Background(), sqlDB, Query{Text: "sonar issue convention"}, req, isolationNow, cfg, filter)
			if err != nil {
				t.Fatalf("SearchWithStatus: %v", err)
			}
			if got := rankedIDs(ranked); !equalIDs(got, want) {
				t.Fatalf("status filter %q returned %v, want exactly %v", filter, got, want)
			}
		})
	}
}

// TestRetrieveEligible_OtherProjectNonLatestStatusStaysIsolated: reaching
// candidate and superseded memories is an explicit, deeper search, but it
// stays inside the project boundary.
func TestSearchWithStatus_NonLatestStatuses_StayInsideTheProject(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	for id, projectID := range map[string]string{"CAND-OWN": isoOwnProject, "CAND-OTHER": isoOtherProject} {
		m := rankTestMemory(id, "pending convention", "", "", isolationNow)
		m.Status = memory.StatusCandidate
		m.ProjectID = sql.NullString{String: projectID, Valid: true}
		m.Organization = sql.NullString{String: isoOrg, Valid: true}
		m.Component = sql.NullString{String: "helper", Valid: true}
		if err := store.Create(ctx, m); err != nil {
			t.Fatalf("Create(%s): %v", id, err)
		}
	}

	req := RequestScope{ProjectID: isoOwnProject, Organization: isoOrg}
	ranked, err := SearchWithStatus(ctx, sqlDB, Query{Text: "pending convention"}, req, isolationNow,
		RankConfig{MinimumScore: currentMinimumScore, MaxMemories: 10}, StatusFilterCandidate)
	if err != nil {
		t.Fatalf("SearchWithStatus: %v", err)
	}
	if got := rankedIDs(ranked); !equalIDs(got, []string{"CAND-OWN"}) {
		t.Fatalf("candidate search returned %v, want only [CAND-OWN]", got)
	}
}

// TestRetrieveEligible_ExplicitProject_IsThatProjectOnly: asking for another
// project reaches that project -- and only it, not the caller's own project,
// not the shared organization, and not global memory.
func TestRetrieveEligible_ExplicitProject_IsThatProjectOnly(t *testing.T) {
	sqlDB := newTestDB(t)
	seedIsolationCorpus(t, sqlDB)

	// The caller sits in project-alpha and asks for project-beta.
	explicit := isoOtherProject
	q := Query{Text: "sonar issue convention", ProjectID: &explicit}
	req := RequestScope{ProjectID: isoOtherProject, Organization: isoOrg}
	cfg := RankConfig{MinimumScore: currentMinimumScore, MaxMemories: 10}

	ranked, err := RetrieveEligible(context.Background(), sqlDB, q, req, isolationNow, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	want := []string{"ISO-LEAK", "ISO-OTHER"}
	if got := rankedIDs(ranked); !equalIDs(got, want) {
		t.Fatalf("explicit project returned %v, want exactly %v", got, want)
	}

	// A bare repo name selects the same project through the SQL filter, and
	// ranking scope agrees once the caller has resolved it.
	bare := "project-beta"
	ranked, err = RetrieveEligible(context.Background(), sqlDB,
		Query{Text: "sonar issue convention", ProjectID: &bare}, req, isolationNow, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible (bare name): %v", err)
	}
	if got := rankedIDs(ranked); !equalIDs(got, want) {
		t.Fatalf("bare-name project returned %v, want exactly %v", got, want)
	}
}

// TestRetrieveEligible_AllProjects_IsExplicitAndReadsEverything: the only way
// across the project boundary without naming a project is to ask for every
// project.
func TestRetrieveEligible_AllProjects_IsExplicitAndReadsEverything(t *testing.T) {
	sqlDB := newTestDB(t)
	seedIsolationCorpus(t, sqlDB)

	cfg := RankConfig{MinimumScore: currentMinimumScore, MaxMemories: 10}
	ranked, err := RetrieveEligible(context.Background(), sqlDB, Query{Text: "sonar issue convention"},
		RequestScope{AllProjects: true}, isolationNow, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	want := []string{"ISO-GLOBAL", "ISO-LEAK", "ISO-ORG", "ISO-OTHER", "ISO-OWN"}
	if got := rankedIDs(ranked); !equalIDs(got, want) {
		t.Fatalf("AllProjects returned %v, want %v", got, want)
	}

	// Lifecycle still applies: asking for every project does not resurrect an
	// invalidated memory.
	store := memory.NewStore(sqlDB)
	if err := store.TransitionStatus(context.Background(), "ISO-LEAK", memory.StatusInvalidated); err != nil {
		t.Fatalf("TransitionStatus: %v", err)
	}
	ranked, err = RetrieveEligible(context.Background(), sqlDB, Query{Text: "sonar issue convention"},
		RequestScope{AllProjects: true}, isolationNow, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	for _, r := range ranked {
		if r.Memory.ID == "ISO-LEAK" {
			t.Fatal("AllProjects returned an invalidated memory")
		}
	}
}

// TestSearch_ProjectFilterTreatsTypedValueLiterally: the project filter is
// caller input. A "_" in a repo name must not match "any one character", or
// a filter meant for one project would return another's.
func TestSearch_ProjectFilterTreatsTypedValueLiterally(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	for id, key := range map[string]string{
		"LIT-UNDERSCORE": "github.com/acme/my_repo",
		"LIT-HYPHEN":     "github.com/acme/my-repo",
		"LIT-OTHER":      "github.com/acme/myxrepo",
	} {
		m := rankTestMemory(id, "literal filter", "", "", isolationNow)
		m.ProjectID = sql.NullString{String: key, Valid: true}
		if err := store.Create(ctx, m); err != nil {
			t.Fatalf("Create(%s): %v", id, err)
		}
	}

	for _, tc := range []struct {
		typed string
		want  []string
	}{
		{"my_repo", []string{"LIT-UNDERSCORE"}},
		{"acme/my_repo", []string{"LIT-UNDERSCORE"}},
		{"github.com/acme/my_repo", []string{"LIT-UNDERSCORE"}},
		{"%", nil},
		{"repo", nil}, // a suffix must start at a "/" boundary, not mid-segment
	} {
		typed := tc.typed
		results, err := Search(ctx, sqlDB, Query{Text: "literal filter", ProjectID: &typed})
		if err != nil {
			t.Fatalf("Search(%q): %v", typed, err)
		}
		var got []string
		for _, r := range results {
			got = append(got, r.Memory.ID)
		}
		sort.Strings(got)
		if !equalIDs(got, tc.want) {
			t.Errorf("project filter %q matched %v, want %v", typed, got, tc.want)
		}
	}
}

// --- the relevance floor ----------------------------------------------------

// weakMatchCorpus stores one memory of the caller's own project that shares
// a single word with a six-word query: in scope, active, and nevertheless
// far too weak a match to surface. Its composite is about 0.14 -- a sixth of
// the query covered, times the project scope multiplier -- well under the
// real default floor of 0.25.
func weakMatchCorpus(t *testing.T, sqlDB *sql.DB) (query string, req RequestScope) {
	t.Helper()
	m := rankTestMemory("FLOOR-WEAK", "alpha", "", "", isolationNow)
	m.Status = memory.StatusVerified
	m.ProjectID = sql.NullString{String: isoOwnProject, Valid: true}
	if err := memory.NewStore(sqlDB).Create(context.Background(), m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	return "alpha bravo charlie delta echo foxtrot", RequestScope{ProjectID: isoOwnProject, Organization: isoOrg}
}

func TestRetrieveEligible_BelowMinimumScoreIsNeverReturned(t *testing.T) {
	sqlDB := newTestDB(t)
	query, req := weakMatchCorpus(t, sqlDB)

	// Calibrate: the memory really does match, and really does score below
	// the floor -- otherwise this test would prove nothing.
	open, err := RetrieveEligible(context.Background(), sqlDB, Query{Text: query}, req, isolationNow,
		RankConfig{MinimumScore: 0, MaxMemories: 10})
	if err != nil {
		t.Fatalf("RetrieveEligible (no floor): %v", err)
	}
	if len(open) != 1 {
		t.Fatalf("calibration: want the weak memory to match with no floor, got %+v", open)
	}
	if s := open[0].CompositeScore; s <= 0 || s >= currentMinimumScore {
		t.Fatalf("calibration: composite %v must be in (0, %v) for this test to mean anything", s, currentMinimumScore)
	}

	floored, err := RetrieveEligible(context.Background(), sqlDB, Query{Text: query}, req, isolationNow,
		RankConfig{MinimumScore: currentMinimumScore, MaxMemories: 10})
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(floored) != 0 {
		t.Fatalf("a memory scoring %v surfaced under a floor of %v: %+v", open[0].CompositeScore, currentMinimumScore, floored)
	}
	if got := Render(floored, 200, 800); got != "" {
		t.Fatalf("below-floor result was rendered into context: %q", got)
	}
}

func TestSearchWithStatus_DefaultSearchHonorsTheFloor_ExplicitStatusDoesNot(t *testing.T) {
	sqlDB := newTestDB(t)
	query, req := weakMatchCorpus(t, sqlDB)
	cfg := RankConfig{MinimumScore: currentMinimumScore, MaxMemories: 10}
	ctx := context.Background()

	for _, filter := range []StatusFilter{"", StatusFilterLatest} {
		ranked, err := SearchWithStatus(ctx, sqlDB, Query{Text: query}, req, isolationNow, cfg, filter)
		if err != nil {
			t.Fatalf("SearchWithStatus(%q): %v", filter, err)
		}
		if len(ranked) != 0 {
			t.Fatalf("default search (%q) returned a below-floor memory: %+v", filter, ranked)
		}
	}

	// An explicit status asks to see lifecycle states that have no composite
	// score at all (a superseded memory scores 0 by definition), so the
	// floor cannot apply there; this is the deliberate deeper search, and the
	// hint that points at it ("try --status=all") depends on it working.
	ranked, err := SearchWithStatus(ctx, sqlDB, Query{Text: query}, req, isolationNow, cfg, StatusFilterAll)
	if err != nil {
		t.Fatalf("SearchWithStatus(all): %v", err)
	}
	if len(ranked) != 1 || ranked[0].Memory.ID != "FLOOR-WEAK" {
		t.Fatalf("status=all should still reach the weak memory, got %+v", ranked)
	}
}
