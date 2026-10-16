// isolation_test.go proves project isolation and the relevance floor through
// Dispatch -- the exact path the hooks (context), mom_search, mom_knows and
// mom_handoff take -- using real git checkouts to establish "the caller's own
// project" the way a real session does.
//
// The failure these guard was seen live: with the caller in
// github.com/sample-org/project-alpha, `context` injected a memory recorded in
// github.com/sample-org/project-beta (same organization, sample-org) because
// it carried a component and so fell back to an organization match.
package daemon

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"testing"

	"mom/internal/config"
	"mom/internal/memory"
	"mom/internal/project"
	"mom/internal/workstream"
)

const (
	shareHubKey  = "github.com/sample-org/project-alpha"
	affiliateKey = "github.com/sample-org/project-beta"
)

// seedIsolationMemories stores five equally relevant verified memories that
// differ only in scope:
//
//	IS-LEAK    project-beta, org sample-org, with a component (the live leak)
//	IS-OTHER   project-beta, org sample-org
//	IS-OWN     project-alpha, org sample-org
//	IS-ORG     sample-org only
//	IS-GLOBAL  neither
func seedIsolationMemories(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	store := memory.NewStore(sqlDB)
	add := func(id, projectID, org, component string) {
		t.Helper()
		m := &memory.Memory{
			ID:      id,
			Type:    memory.TypeConvention,
			Status:  memory.StatusVerified,
			Title:   "sonar convention",
			Summary: "sonar convention summary for " + id,
		}
		if projectID != "" {
			m.ProjectID = sql.NullString{String: projectID, Valid: true}
		}
		if org != "" {
			m.Organization = sql.NullString{String: org, Valid: true}
		}
		if component != "" {
			m.Component = sql.NullString{String: component, Valid: true}
		}
		if err := store.Create(context.Background(), m); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	add("IS-LEAK", affiliateKey, "sample-org", "project-beta-helper")
	add("IS-OTHER", affiliateKey, "sample-org", "")
	add("IS-OWN", shareHubKey, "sample-org", "")
	add("IS-ORG", "", "sample-org", "")
	add("IS-GLOBAL", "", "", "")
}

func sortedResultIDs(resp Response) []string {
	ids := make([]string, len(resp.Results))
	for i, r := range resp.Results {
		ids[i] = r.ID
	}
	sort.Strings(ids)
	return ids
}

func joined(ids []string) string { return strings.Join(ids, ",") }

func TestDetectScope_FoldsSSHAliasRemote(t *testing.T) {
	dir := gitProjectDir(t, "git@github.com-personal:ygrip/pi-jar.git")
	scope, err := detectScope(context.Background(), newTestDB(t), dir)
	if err != nil {
		t.Fatalf("detectScope: %v", err)
	}
	if scope.ProjectID != "github.com/ygrip/pi-jar" || scope.Organization != "ygrip" {
		t.Fatalf("scope = %+v, want project github.com/ygrip/pi-jar in organization ygrip", scope)
	}
}

func TestDispatch_Context_IsProjectIsolated(t *testing.T) {
	sqlDB := newTestDB(t)
	seedIsolationMemories(t, sqlDB)
	cfg := config.DefaultConfig() // the real floor, 0.25
	dir := gitProjectDir(t, "git@github.com:sample-org/project-alpha.git")

	resp := Dispatch(context.Background(), sqlDB, &cfg, Request{
		Version: CurrentVersion, Action: ActionContext, CWD: dir, Prompt: "sonar convention",
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(context): %+v", resp.Error)
	}

	got := append([]string(nil), resp.Memories...)
	sort.Strings(got)
	if want := "IS-GLOBAL,IS-ORG,IS-OWN"; joined(got) != want {
		t.Fatalf("context injected %v, want exactly [%s] and nothing from %s", got, want, affiliateKey)
	}
	for _, leaked := range []string{"IS-LEAK", "IS-OTHER"} {
		if strings.Contains(resp.Context, leaked) {
			t.Fatalf("rendered context carries %s from another project:\n%s", leaked, resp.Context)
		}
	}
}

func TestDispatch_Search_IsProjectIsolated(t *testing.T) {
	sqlDB := newTestDB(t)
	seedIsolationMemories(t, sqlDB)
	cfg := config.DefaultConfig()
	dir := gitProjectDir(t, "git@github.com:sample-org/project-alpha.git")

	search := func(status, projectArg *string) Response {
		t.Helper()
		resp := Dispatch(context.Background(), sqlDB, &cfg, Request{
			Version: CurrentVersion, Action: ActionSearch, CWD: dir, Prompt: "sonar convention",
			Search: &SearchRequest{Status: status, ProjectID: projectArg},
		})
		if resp.Error != nil {
			t.Fatalf("Dispatch(search): %+v", resp.Error)
		}
		return resp
	}
	str := func(s string) *string { return &s }

	t.Run("default is the caller's own project, its organization, and global", func(t *testing.T) {
		for _, status := range []*string{nil, str("all")} {
			resp := search(status, nil)
			if got, want := joined(sortedResultIDs(resp)), "IS-GLOBAL,IS-ORG,IS-OWN"; got != want {
				t.Fatalf("default search (status %v) returned [%s], want [%s]", status, got, want)
			}
			if resp.Project != shareHubKey {
				t.Errorf("Response.Project = %q, want the caller's own %q", resp.Project, shareHubKey)
			}
		}
	})

	t.Run("an explicit other project is read, and that project only", func(t *testing.T) {
		for _, typed := range []string{"project-beta", "sample-org/project-beta", affiliateKey} {
			resp := search(nil, str(typed))
			if got, want := joined(sortedResultIDs(resp)), "IS-LEAK,IS-OTHER"; got != want {
				t.Fatalf("search project=%q returned [%s], want [%s]", typed, got, want)
			}
			if resp.Project != affiliateKey {
				t.Errorf("project=%q: Response.Project = %q, want the resolved %q", typed, resp.Project, affiliateKey)
			}
		}
	})

	t.Run("star is the only way across every project", func(t *testing.T) {
		resp := search(nil, str("*"))
		if got, want := joined(sortedResultIDs(resp)), "IS-GLOBAL,IS-LEAK,IS-ORG,IS-OTHER,IS-OWN"; got != want {
			t.Fatalf("search project=* returned [%s], want [%s]", got, want)
		}
		if resp.Project != project.AllProjects {
			t.Errorf("Response.Project = %q, want %q", resp.Project, project.AllProjects)
		}
	})

	t.Run("star with no match says so without suggesting a project", func(t *testing.T) {
		resp := Dispatch(context.Background(), sqlDB, &cfg, Request{
			Version: CurrentVersion, Action: ActionSearch, CWD: dir, Prompt: "zzznothingmatchesthis",
			Search: &SearchRequest{ProjectID: str("*")},
		})
		if resp.Error != nil {
			t.Fatalf("Dispatch(search): %+v", resp.Error)
		}
		if len(resp.Results) != 0 || len(resp.SuggestedProjects) != 0 {
			t.Fatalf("want no results and no project suggestions for '*', got %+v", resp)
		}
	})
}

func TestDispatch_Search_AmbiguousBareProjectIsRefused(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	for id, key := range map[string]string{
		"AM-1": "github.com/ygrip/punakawan",
		"AM-2": "github.com/example-team/punakawan",
	} {
		m := &memory.Memory{
			ID: id, Type: memory.TypeDecision, Status: memory.StatusVerified,
			ProjectID: sql.NullString{String: key, Valid: true},
			Title:     "gremlin gremlin", Summary: "gremlin summary",
		}
		if err := store.Create(context.Background(), m); err != nil {
			t.Fatal(err)
		}
	}
	cfg := testConfig()

	bare := "punakawan"
	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion, Action: ActionSearch, Prompt: "gremlin",
		Search: &SearchRequest{ProjectID: &bare},
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("an ambiguous project must be refused as an invalid request, got %+v", resp)
	}
	for _, key := range []string{"github.com/ygrip/punakawan", "github.com/example-team/punakawan"} {
		if !strings.Contains(resp.Error.Message, key) {
			t.Errorf("error %q does not name candidate %q", resp.Error.Message, key)
		}
	}

	// Naming the owner is enough to disambiguate.
	owner := "ygrip/punakawan"
	resp = Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion, Action: ActionSearch, Prompt: "gremlin",
		Search: &SearchRequest{ProjectID: &owner},
	})
	if resp.Error != nil || len(resp.Results) != 1 || resp.Results[0].ID != "AM-1" {
		t.Fatalf("search project=ygrip/punakawan = %+v, want only AM-1", resp)
	}
}

func TestDispatch_Knows_IsProjectScoped(t *testing.T) {
	sqlDB := newTestDB(t)
	seedIsolationMemories(t, sqlDB)
	dir := gitProjectDir(t, "git@github.com:sample-org/project-alpha.git")
	cfg := testConfig()

	knows := func(projectArg *string) Response {
		t.Helper()
		limit := 50
		return Dispatch(context.Background(), sqlDB, cfg, Request{
			Version: CurrentVersion, Action: ActionKnows, CWD: dir,
			Knows: &KnowsRequest{ProjectID: projectArg, Limit: &limit},
		})
	}
	ids := func(resp Response) string {
		var out []string
		for _, k := range resp.Knowledge {
			out = append(out, k.ID)
		}
		sort.Strings(out)
		return joined(out)
	}

	if resp := knows(nil); resp.Error != nil || ids(resp) != "IS-OWN" {
		t.Fatalf("knows (default) = [%s] err=%+v, want only the caller's own project's [IS-OWN]", ids(resp), resp.Error)
	}
	bare := "project-beta"
	if resp := knows(&bare); resp.Error != nil || ids(resp) != "IS-LEAK,IS-OTHER" {
		t.Fatalf("knows project=project-beta = [%s] err=%+v, want [IS-LEAK,IS-OTHER]", ids(resp), resp.Error)
	}
	star := "*"
	if resp := knows(&star); resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf(`knows project="*" must be refused (browse is one project at a time), got %+v`, resp)
	}
}

func TestDispatch_Handoff_ResolvesOrRefusesTypedProjects(t *testing.T) {
	sqlDB := newTestDB(t)
	seedIsolationMemories(t, sqlDB)
	ws := &workstream.Workstream{
		ProjectID: affiliateKey,
		Branch:    sql.NullString{String: "feature/x", Valid: true},
		Goal:      sql.NullString{String: "ship the helper", Valid: true},
		Status:    workstream.StatusActive,
	}
	if err := workstream.NewStore(sqlDB).Create(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	dir := gitProjectDir(t, "git@github.com:sample-org/project-alpha.git")

	handoff := func(projectArg string) Response {
		return Dispatch(context.Background(), sqlDB, cfg, Request{
			Version: CurrentVersion, Action: ActionHandoff, CWD: dir,
			Handoff: &HandoffRequest{ProjectID: projectArg, Branch: "feature/x"},
		})
	}

	// The caller's own project has no workstream on that branch: its handoff
	// must not borrow the sibling's.
	if resp := handoff(""); resp.Error != nil || strings.Contains(resp.Handoff, "ship the helper") || resp.Project != shareHubKey {
		t.Fatalf("default handoff = %+v, want project-alpha's own (empty) handoff", resp)
	}
	// An explicit project, even typed bare, reads that project's.
	if resp := handoff("project-beta"); resp.Error != nil || !strings.Contains(resp.Handoff, "ship the helper") || resp.Project != affiliateKey {
		t.Fatalf("handoff project=project-beta = %+v, want the project-beta workstream", resp)
	}
	if resp := handoff("*"); resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf(`handoff project="*" must be refused, got %+v`, resp)
	}
}

func TestDispatch_WorkstreamSet_ResolvesTypedProject(t *testing.T) {
	sqlDB := newTestDB(t)
	seedIsolationMemories(t, sqlDB)
	cfg := testConfig()
	goal := "tidy the helper"

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion, Action: ActionWorkstreamSet,
		WorkstreamSet: &WorkstreamRequest{ProjectID: "project-beta", Branch: "main", Goal: &goal},
	})
	if resp.Error != nil {
		t.Fatalf("workstream_set: %+v", resp.Error)
	}
	if _, err := workstream.NewStore(sqlDB).FindActiveByBranch(context.Background(), affiliateKey, "main"); err != nil {
		t.Fatalf("the workstream was not recorded under the resolved key %s: %v", affiliateKey, err)
	}
	var strays int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM workstreams WHERE project_id = 'project-beta'`).Scan(&strays); err != nil {
		t.Fatal(err)
	}
	if strays != 0 {
		t.Fatalf("%d workstream row(s) were written under the bare name 'project-beta'", strays)
	}
}

func TestDispatch_Remember_ReportsTheStoredProject(t *testing.T) {
	sqlDB := newTestDB(t)
	seedIsolationMemories(t, sqlDB)

	resp := Dispatch(context.Background(), sqlDB, testConfig(), Request{
		Version: CurrentVersion, Action: ActionRemember,
		Remember: &RememberRequest{
			Type: "learning", Title: "owner/repo typed", Summary: "typed without a host",
			ProjectID: "sample-org/project-beta",
		},
	})
	if resp.Error != nil {
		t.Fatalf("remember: %+v", resp.Error)
	}
	if resp.Project != affiliateKey {
		t.Fatalf("Response.Project = %q, want the key it was stored under, %q", resp.Project, affiliateKey)
	}
}

// --- the relevance floor ----------------------------------------------------

// seedWeakMatch stores one in-scope, verified memory that shares a single
// word with a six-word prompt: a genuinely weak match whose composite score is
// about 0.14, under the real default floor of 0.25.
func seedWeakMatch(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	m := &memory.Memory{
		ID: "FLOOR-WEAK", Type: memory.TypeLearning, Status: memory.StatusVerified,
		ProjectID: sql.NullString{String: shareHubKey, Valid: true},
		Title:     "alpha", Summary: "alpha",
	}
	if err := memory.NewStore(sqlDB).Create(context.Background(), m); err != nil {
		t.Fatal(err)
	}
}

const weakPrompt = "alpha bravo charlie delta echo foxtrot"

func TestDispatch_Context_NeverInjectsABelowFloorMemory(t *testing.T) {
	sqlDB := newTestDB(t)
	seedWeakMatch(t, sqlDB)
	dir := gitProjectDir(t, "git@github.com:sample-org/project-alpha.git")

	// Calibrate: with no floor the memory is a match, so the empty result
	// below is the floor's doing and not an artifact of the fixture.
	open := testConfig() // MinimumScore 0
	resp := Dispatch(context.Background(), sqlDB, open, Request{
		Version: CurrentVersion, Action: ActionContext, CWD: dir, Prompt: weakPrompt,
	})
	if resp.Error != nil || len(resp.Memories) != 1 {
		t.Fatalf("calibration: with no floor the weak memory should match, got %+v", resp)
	}

	floored := config.DefaultConfig() // MinimumScore 0.25
	resp = Dispatch(context.Background(), sqlDB, &floored, Request{
		Version: CurrentVersion, Action: ActionContext, CWD: dir, Prompt: weakPrompt,
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(context): %+v", resp.Error)
	}
	if len(resp.Memories) != 0 || resp.Context != "" {
		t.Fatalf("a below-floor memory was injected: memories=%v context=%q", resp.Memories, resp.Context)
	}
}

func TestDispatch_Search_DefaultHonorsTheFloorAndKeepsTheHint(t *testing.T) {
	sqlDB := newTestDB(t)
	seedWeakMatch(t, sqlDB)
	dir := gitProjectDir(t, "git@github.com:sample-org/project-alpha.git")
	floored := config.DefaultConfig()

	resp := Dispatch(context.Background(), sqlDB, &floored, Request{
		Version: CurrentVersion, Action: ActionSearch, CWD: dir, Prompt: weakPrompt,
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(search): %+v", resp.Error)
	}
	if len(resp.Results) != 0 {
		t.Fatalf("default search returned a below-floor memory: %+v", resp.Results)
	}
	// The existing "no results" hint still points at the deeper search.
	if resp.BroaderMatches != 1 {
		t.Fatalf("BroaderMatches = %d, want the hint for the one wider match", resp.BroaderMatches)
	}

	all := "all"
	resp = Dispatch(context.Background(), sqlDB, &floored, Request{
		Version: CurrentVersion, Action: ActionSearch, CWD: dir, Prompt: weakPrompt,
		Search: &SearchRequest{Status: &all},
	})
	if resp.Error != nil || len(resp.Results) != 1 || resp.Results[0].ID != "FLOOR-WEAK" {
		t.Fatalf("status=all is the explicit deeper search and should reach it, got %+v", resp)
	}
}
