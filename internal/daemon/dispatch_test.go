package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"mom/internal/config"
	"mom/internal/events"
	"mom/internal/journal"
	"mom/internal/memory"
	"mom/internal/project"
	"mom/internal/workstream"
)

// requireGit skips the test if the git binary is unavailable, mirroring
// internal/project/fallback_test.go's helper of the same name.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
}

// runGit runs a git command in dir, failing the test on error, mirroring
// internal/project/fallback_test.go's helper of the same name.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=mom-test", "GIT_AUTHOR_EMAIL=mom-test@example.com",
		"GIT_COMMITTER_NAME=mom-test", "GIT_COMMITTER_EMAIL=mom-test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// gitProjectDir creates a real git repository (with an "origin" remote set
// to remoteURL) under t.TempDir(), so that detectScope(ctx, db, dir)
// resolves a real, deterministic project key via
// project.DetectProjectKeyWithFallback — needed by the workstream-injection
// tests below, which must associate a workstream row with the exact project
// id dispatchContext will independently derive from CWD.
func gitProjectDir(t *testing.T, remoteURL string) string {
	t.Helper()
	requireGit(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "remote", "add", "origin", remoteURL)
	return dir
}

func TestDetectScope_NonGitDirectoryUsesPathProject(t *testing.T) {
	scope, err := detectScope(context.Background(), newTestDB(t), t.TempDir())
	if err != nil {
		t.Fatalf("detectScope outside Git: %v", err)
	}
	if !strings.HasPrefix(scope.ProjectID, project.LocalPathProjectKeyPrefix) {
		t.Errorf("project id = %q, want %q prefix", scope.ProjectID, project.LocalPathProjectKeyPrefix)
	}
	if scope.Organization != "" {
		t.Errorf("organization = %q, want empty for path-local project", scope.Organization)
	}
}

// TestDispatch_Context proves the "context" action calls all the way
// through to the real internal/retrieval stack against a real, migrated
// sqlite db: a seeded, verified memory matching the prompt comes back
// rendered in Response.Context and listed in Response.Memories.
func TestDispatch_Context(t *testing.T) {
	sqlDB := newTestDB(t)
	seedMemory(t, sqlDB, "D001", "flywheel")
	cfg := testConfig()

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Prompt:  "flywheel",
	})

	if resp.Error != nil {
		t.Fatalf("Dispatch(context): unexpected error %+v", resp.Error)
	}
	if resp.Context == "" {
		t.Fatal("Dispatch(context): want non-empty Context")
	}
	if len(resp.Memories) != 1 || resp.Memories[0] != "D001" {
		t.Fatalf("Dispatch(context): want Memories=[D001], got %+v", resp.Memories)
	}
	if resp.Tokens <= 0 {
		t.Fatalf("Dispatch(context): want Tokens > 0, got %d", resp.Tokens)
	}
}

// TestDispatch_Search proves the "search" action calls through to
// retrieval against a real db, and that req.Search's filters are actually
// applied (a Type filter that excludes the seeded memory's type yields no
// results, even though the text matches).
func TestDispatch_Search(t *testing.T) {
	sqlDB := newTestDB(t)
	seedMemory(t, sqlDB, "D002", "gearbox")
	cfg := testConfig()

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSearch,
		Prompt:  "gearbox",
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(search): unexpected error %+v", resp.Error)
	}
	if len(resp.Results) != 1 || resp.Results[0].ID != "D002" {
		t.Fatalf("Dispatch(search): want Results=[D002], got %+v", resp.Results)
	}

	wrongType := string(memory.TypeConstraint) // seeded memory is TypeDecision
	filtered := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSearch,
		Prompt:  "gearbox",
		Search:  &SearchRequest{Type: &wrongType},
	})
	if filtered.Error != nil {
		t.Fatalf("Dispatch(search, filtered): unexpected error %+v", filtered.Error)
	}
	if len(filtered.Results) != 0 {
		t.Fatalf("Dispatch(search, filtered): want no results with a mismatched Type filter, got %+v", filtered.Results)
	}
}

// TestDispatch_Search_StatusFilter proves mom-5w5.6's status breadth filter:
// "latest" (default/unset) reproduces automatic retrieval's verified/active-
// only behavior, "candidate"/"superseded" reach exactly one lifecycle
// status each, and "all" reaches every status — an explicit search is no
// longer identical to automatic context injection for status filtering.
func TestDispatch_Search_StatusFilter(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	store := memory.NewStore(sqlDB)

	seed := func(id string, status memory.Status) {
		t.Helper()
		m := &memory.Memory{
			ID:      id,
			Type:    memory.TypeDecision,
			Status:  status,
			Title:   "camshaft camshaft",
			Summary: "camshaft camshaft summary",
		}
		if err := store.Create(context.Background(), m); err != nil {
			t.Fatalf("seed memory %q: %v", id, err)
		}
	}
	seed("D010", memory.StatusVerified)
	seed("D011", memory.StatusCandidate)
	seed("D012", memory.StatusSuperseded)

	search := func(status *string) []SearchResult {
		t.Helper()
		resp := Dispatch(context.Background(), sqlDB, cfg, Request{
			Version: CurrentVersion,
			Action:  ActionSearch,
			Prompt:  "camshaft",
			Search:  &SearchRequest{Status: status},
		})
		if resp.Error != nil {
			t.Fatalf("Dispatch(search, status=%v): unexpected error %+v", status, resp.Error)
		}
		return resp.Results
	}
	ids := func(results []SearchResult) map[string]string {
		m := make(map[string]string, len(results))
		for _, r := range results {
			m[r.ID] = r.Status
		}
		return m
	}

	if got := ids(search(nil)); len(got) != 1 || got["D010"] != string(memory.StatusVerified) {
		t.Errorf("search(status=nil/latest): want only D010 (verified), got %+v", got)
	}

	latest := "latest"
	if got := ids(search(&latest)); len(got) != 1 || got["D010"] != string(memory.StatusVerified) {
		t.Errorf("search(status=latest): want only D010 (verified), got %+v", got)
	}

	candidate := "candidate"
	if got := ids(search(&candidate)); len(got) != 1 || got["D011"] != string(memory.StatusCandidate) {
		t.Errorf("search(status=candidate): want only D011 (candidate), got %+v", got)
	}

	superseded := "superseded"
	if got := ids(search(&superseded)); len(got) != 1 || got["D012"] != string(memory.StatusSuperseded) {
		t.Errorf("search(status=superseded): want only D012 (superseded), got %+v", got)
	}

	all := "all"
	if got := ids(search(&all)); len(got) != 3 {
		t.Errorf("search(status=all): want all 3 statuses (D010,D011,D012), got %+v", got)
	} else {
		if got["D010"] != string(memory.StatusVerified) || got["D011"] != string(memory.StatusCandidate) || got["D012"] != string(memory.StatusSuperseded) {
			t.Errorf("search(status=all): want correct per-memory statuses, got %+v", got)
		}
	}

	bogus := "not-a-real-filter"
	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSearch,
		Prompt:  "camshaft",
		Search:  &SearchRequest{Status: &bogus},
	})
	if resp.Error == nil {
		t.Fatal("search(status=<bogus>): want an error, got none")
	}
}

// TestDispatch_Search_LimitOverridesMaxMemories proves mom-pyg: an explicit
// Search.Limit changes the actual number of results "search" returns, not
// just the SQL candidate-fetch cap — cfg.Context.MaxMemories alone (2 here)
// would otherwise silently truncate every search response to 2 regardless
// of what the caller asked for.
func TestDispatch_Search_LimitOverridesMaxMemories(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Context.MaxMemories = 2

	store := memory.NewStore(sqlDB)
	for i := 0; i < 5; i++ {
		id := "D050" + string(rune('0'+i))
		m := &memory.Memory{
			ID:      id,
			Type:    memory.TypeDecision,
			Status:  memory.StatusVerified,
			Title:   "manifold manifold",
			Summary: "manifold manifold summary",
		}
		if err := store.Create(context.Background(), m); err != nil {
			t.Fatalf("seed memory %q: %v", id, err)
		}
	}

	search := func(limit *int) Response {
		t.Helper()
		return Dispatch(context.Background(), sqlDB, cfg, Request{
			Version: CurrentVersion,
			Action:  ActionSearch,
			Prompt:  "manifold",
			Search:  &SearchRequest{Limit: limit},
		})
	}

	five := 5
	if resp := search(&five); resp.Error != nil || len(resp.Results) != 5 {
		t.Fatalf("search(Limit=5): want 5 results, got %d results, err=%+v", len(resp.Results), resp.Error)
	}

	if resp := search(nil); resp.Error != nil || len(resp.Results) != 2 {
		t.Fatalf("search(Limit=nil): want default MaxMemories (2) results, got %d results, err=%+v", len(resp.Results), resp.Error)
	}

	if resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSearch,
		Prompt:  "manifold",
	}); resp.Error != nil || len(resp.Results) != 2 {
		t.Fatalf("search(Search=nil): want default MaxMemories (2) results, got %d results, err=%+v", len(resp.Results), resp.Error)
	}

	zero := 0
	if resp := search(&zero); resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("search(Limit=0): want %q error, got %+v", ErrCodeInvalidRequest, resp.Error)
	}

	negative := -1
	if resp := search(&negative); resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("search(Limit=-1): want %q error, got %+v", ErrCodeInvalidRequest, resp.Error)
	}
}

// TestDispatch_Search_BroaderMatchesHint is the mom-jko regression test:
// a default ("latest") search that finds nothing should say so, but when
// a "status: all" search for the same query+scope would have found
// something (here, a candidate-status memory that automatic retrieval
// hard-excludes), the response's BroaderMatches count should say so too,
// so a zero-result search doesn't look like the data was never recorded.
func TestDispatch_Search_BroaderMatchesHint(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	store := memory.NewStore(sqlDB)

	m := &memory.Memory{
		ID:      "D020",
		Type:    memory.TypeDecision,
		Status:  memory.StatusCandidate,
		Title:   "turbocharger turbocharger",
		Summary: "turbocharger turbocharger summary",
	}
	if err := store.Create(context.Background(), m); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSearch,
		Prompt:  "turbocharger",
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(search): unexpected error %+v", resp.Error)
	}
	if len(resp.Results) != 0 {
		t.Fatalf("Dispatch(search): want no Results under the default filter (candidate-only match), got %+v", resp.Results)
	}
	if resp.BroaderMatches != 1 {
		t.Fatalf("Dispatch(search): want BroaderMatches=1 (the candidate match), got %d", resp.BroaderMatches)
	}

	// A query that matches nothing at all, under any status, must report
	// BroaderMatches=0 rather than a false hint.
	empty := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSearch,
		Prompt:  "zzznomatchingtermzzz",
	})
	if empty.Error != nil {
		t.Fatalf("Dispatch(search, no match at all): unexpected error %+v", empty.Error)
	}
	if len(empty.Results) != 0 || empty.BroaderMatches != 0 {
		t.Fatalf("Dispatch(search, no match at all): want zero Results and zero BroaderMatches, got Results=%+v BroaderMatches=%d",
			empty.Results, empty.BroaderMatches)
	}

	// A non-"latest" explicit status filter that itself finds nothing must
	// not report a BroaderMatches hint — it already saw the wider filter.
	all := "all"
	explicit := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSearch,
		Prompt:  "zzznomatchingtermzzz",
		Search:  &SearchRequest{Status: &all},
	})
	if explicit.Error != nil {
		t.Fatalf("Dispatch(search, status=all, no match): unexpected error %+v", explicit.Error)
	}
	if explicit.BroaderMatches != 0 {
		t.Fatalf("Dispatch(search, status=all, no match): want BroaderMatches=0, got %d", explicit.BroaderMatches)
	}
}

// TestDispatch_Search_SuggestsProjectOnTypo proves a "search" request whose
// explicit Search.ProjectID matches no known project (a likely typo, the
// read-side counterpart to internal/project.ValidateProjectID's write-side
// rejection) surfaces the closest real project key(s) in
// Response.SuggestedProjects.
func TestDispatch_Search_SuggestsProjectOnTypo(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	store := memory.NewStore(sqlDB)

	m := &memory.Memory{
		ID:        "D040",
		Type:      memory.TypeDecision,
		Status:    memory.StatusVerified,
		ProjectID: sql.NullString{String: "github.com/acme/punakawan", Valid: true},
		Title:     "gremlin gremlin",
		Summary:   "gremlin gremlin summary",
	}
	if err := store.Create(context.Background(), m); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	typo := "punokawan"
	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSearch,
		Prompt:  "gremlin",
		Search:  &SearchRequest{ProjectID: &typo},
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(search, project typo): unexpected error %+v", resp.Error)
	}
	if len(resp.Results) != 0 {
		t.Fatalf("Dispatch(search, project typo): want no Results (typo matches no project), got %+v", resp.Results)
	}
	if len(resp.SuggestedProjects) != 1 || resp.SuggestedProjects[0] != "github.com/acme/punakawan" {
		t.Fatalf("Dispatch(search, project typo): want SuggestedProjects=[github.com/acme/punakawan], got %+v", resp.SuggestedProjects)
	}

	// No close match at all -> no suggestion.
	unrelated := "totally-unrelated-project-name"
	noSuggestion := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSearch,
		Prompt:  "gremlin",
		Search:  &SearchRequest{ProjectID: &unrelated},
	})
	if noSuggestion.Error != nil {
		t.Fatalf("Dispatch(search, unrelated project): unexpected error %+v", noSuggestion.Error)
	}
	if len(noSuggestion.SuggestedProjects) != 0 {
		t.Fatalf("Dispatch(search, unrelated project): want no SuggestedProjects, got %+v", noSuggestion.SuggestedProjects)
	}
}

// TestDispatch_Remember proves the "remember" action calls through to
// internal/memory.Store.Create for real: the returned MemoryID actually
// exists in the db afterward, as a candidate.
func TestDispatch_Remember(t *testing.T) {
	sqlDB := newTestDB(t)

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version: CurrentVersion,
		Action:  ActionRemember,
		Remember: &RememberRequest{
			Type:    string(memory.TypeConstraint),
			Title:   "RemoteDriver must be selected first",
			Summary: "Select RemoteDriver before browser creation.",
		},
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(remember): unexpected error %+v", resp.Error)
	}
	if resp.MemoryID == "" {
		t.Fatal("Dispatch(remember): want a non-empty MemoryID")
	}

	store := memory.NewStore(sqlDB)
	m, err := store.Get(context.Background(), resp.MemoryID)
	if err != nil {
		t.Fatalf("Get(%s): %v", resp.MemoryID, err)
	}
	if m.Status != memory.StatusCandidate {
		t.Fatalf("remembered memory status = %q, want %q", m.Status, memory.StatusCandidate)
	}
	if m.Title != "RemoteDriver must be selected first" {
		t.Fatalf("remembered memory title = %q, want the request's title", m.Title)
	}
}

// TestDispatch_Remember_StatusOverride proves req.Remember.Status
// (mom-5w5.3) is honored end-to-end when it names a valid status, and
// falls back to the pre-existing "candidate" default when it does not —
// covering both directions of the added field without changing
// TestDispatch_Remember's own no-Status-set behavior above.
func TestDispatch_Remember_StatusOverride(t *testing.T) {
	sqlDB := newTestDB(t)

	verified := Dispatch(context.Background(), sqlDB, nil, Request{
		Version: CurrentVersion,
		Action:  ActionRemember,
		Remember: &RememberRequest{
			Type:    string(memory.TypeConstraint),
			Title:   "Explicit agent decision",
			Summary: "Never create a local WebDriver in CI.",
			Status:  string(memory.StatusVerified),
		},
	})
	if verified.Error != nil {
		t.Fatalf("Dispatch(remember, status=verified): unexpected error %+v", verified.Error)
	}
	store := memory.NewStore(sqlDB)
	m, err := store.Get(context.Background(), verified.MemoryID)
	if err != nil {
		t.Fatalf("Get(%s): %v", verified.MemoryID, err)
	}
	if m.Status != memory.StatusVerified {
		t.Fatalf("remembered memory status = %q, want %q", m.Status, memory.StatusVerified)
	}

	invalid := Dispatch(context.Background(), sqlDB, nil, Request{
		Version: CurrentVersion,
		Action:  ActionRemember,
		Remember: &RememberRequest{
			Type:    string(memory.TypeConstraint),
			Title:   "Garbage status falls back",
			Summary: "An unrecognized status should not error or leak through.",
			Status:  "not-a-real-status",
		},
	})
	if invalid.Error != nil {
		t.Fatalf("Dispatch(remember, status=garbage): unexpected error %+v", invalid.Error)
	}
	m2, err := store.Get(context.Background(), invalid.MemoryID)
	if err != nil {
		t.Fatalf("Get(%s): %v", invalid.MemoryID, err)
	}
	if m2.Status != memory.StatusCandidate {
		t.Fatalf("remembered memory status = %q, want fallback %q for an invalid Status", m2.Status, memory.StatusCandidate)
	}
}

// TestDispatch_Get proves the "get" action fetches a complete memory
// (including body, tags, and evidence — the detail "search"/"context"
// withhold) for a found id, and returns a clean not_found ProtocolError
// (never a panic) for one that doesn't exist.
func TestDispatch_Get(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	m := &memory.Memory{
		ID:       "D010",
		Type:     memory.TypeDecision,
		Status:   memory.StatusActive,
		Title:    "Use RemoteDriver",
		Summary:  "Select RemoteDriver before browser creation.",
		Body:     sql.NullString{String: "Full rationale: the grid requires explicit driver selection.", Valid: true},
		Tags:     []string{"selenium", "grid"},
		Evidence: []string{"test:TestGridConnects"},
	}
	if err := store.Create(context.Background(), m); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, testConfig(), Request{
		Version:  CurrentVersion,
		Action:   ActionGet,
		MemoryID: "D010",
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(get): unexpected error %+v", resp.Error)
	}
	if resp.Memory == nil {
		t.Fatal("Dispatch(get): want a non-nil Memory")
	}
	if resp.Memory.ID != "D010" || resp.Memory.Title != m.Title {
		t.Fatalf("Dispatch(get): unexpected memory %+v", resp.Memory)
	}
	if resp.Memory.Body != m.Body.String {
		t.Fatalf("Dispatch(get): Body = %q, want %q", resp.Memory.Body, m.Body.String)
	}
	if len(resp.Memory.Tags) != 2 || len(resp.Memory.Evidence) != 1 {
		t.Fatalf("Dispatch(get): want 2 tags and 1 evidence entry, got %+v", resp.Memory)
	}

	notFound := Dispatch(context.Background(), sqlDB, testConfig(), Request{
		Version:  CurrentVersion,
		Action:   ActionGet,
		MemoryID: "D999",
	})
	if notFound.Error == nil || notFound.Error.Code != ErrCodeNotFound {
		t.Fatalf("Dispatch(get, missing id): want %q error, got %+v", ErrCodeNotFound, notFound)
	}
}

// TestDispatch_Event proves the "event" action (mom-1ck.4) really journals
// a structured event: a "test" event sent through Dispatch lands as an
// actual row in internal/journal, readable back via ListBySession, with
// its payload preserved intact.
func TestDispatch_Event(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version:      CurrentVersion,
		Action:       ActionEvent,
		Session:      "ses_event_1",
		EventType:    string(events.EventTest),
		EventPayload: json.RawMessage(`{"command":"go test ./...","status":"passed"}`),
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(event): unexpected error %+v", resp.Error)
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(context.Background(), "ses_event_1")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListBySession: want 1 event, got %d (%+v)", len(got), got)
	}
	if got[0].Type != events.EventTest {
		t.Fatalf("journaled event Type = %q, want %q", got[0].Type, events.EventTest)
	}
	if got[0].Payload["command"] != "go test ./..." || got[0].Payload["status"] != "passed" {
		t.Fatalf("journaled event Payload = %+v, want command/status preserved", got[0].Payload)
	}
}

// TestDispatch_Event_TurnEnd_DerivesUnresolvedFailures proves dispatchEvent
// fills in a turn_end event's unresolved_failures from this session's
// tool_failure events since the prior turn_end (mom-1ck.9): a session with
// a recorded failure produces a non-empty list naming it, while a
// subsequent turn_end in the same session (after the failure has already
// been attributed to the first turn) produces an empty list.
func TestDispatch_Event_TurnEnd_DerivesUnresolvedFailures(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	ctx := context.Background()
	session := "ses_turnend_failures"

	dispatchOrFail := func(evType events.EventType, payload string) {
		t.Helper()
		resp := Dispatch(ctx, sqlDB, cfg, Request{
			Version:      CurrentVersion,
			Action:       ActionEvent,
			Session:      session,
			EventType:    string(evType),
			EventPayload: json.RawMessage(payload),
		})
		if resp.Error != nil {
			t.Fatalf("Dispatch(%s): unexpected error %+v", evType, resp.Error)
		}
	}

	dispatchOrFail(events.EventToolFailure, `{"tool":"Bash","reason":"exit 1"}`)
	dispatchOrFail(events.EventTurnEnd, `{"files_touched":["a.go"],"test_state":"failed"}`)

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(ctx, session)
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ListBySession: want 2 events, got %d (%+v)", len(got), got)
	}
	firstTurnEnd := got[1]
	failures, ok := firstTurnEnd.Payload["unresolved_failures"].([]interface{})
	if !ok || len(failures) != 1 || failures[0] != "Bash: exit 1" {
		t.Fatalf("first turn_end unresolved_failures = %+v, want [\"Bash: exit 1\"]", firstTurnEnd.Payload["unresolved_failures"])
	}

	// A second turn_end with no new tool_failure since the first turn_end
	// must come back empty — the earlier failure was already attributed
	// to the turn it happened in.
	dispatchOrFail(events.EventTurnEnd, `{"files_touched":["b.go"],"test_state":"passed"}`)

	got, err = store.ListBySession(ctx, session)
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("ListBySession: want 3 events, got %d (%+v)", len(got), got)
	}
	secondTurnEnd := got[2]
	if v := secondTurnEnd.Payload["unresolved_failures"]; v != nil {
		if s, ok := v.([]interface{}); !ok || len(s) != 0 {
			t.Fatalf("second turn_end unresolved_failures = %+v, want empty/absent", v)
		}
	}
}

// TestDispatch_Event_CandidateExtraction_OffByDefault proves that with
// config.Learning.AutoCandidates left at its default (false), a turn_end
// whose turn contains an obvious §20 trigger phrase produces zero candidate
// memories — the feature does not run at all unless explicitly enabled
// (mom-u2z.1).
func TestDispatch_Event_CandidateExtraction_OffByDefault(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	if cfg.Learning.AutoCandidates {
		t.Fatal("testConfig() must default AutoCandidates to false for this test to be meaningful")
	}
	ctx := context.Background()
	session := "ses_extract_off"

	dispatchOrFail(t, sqlDB, cfg, session, events.EventPrompt, `{"prompt":"the root cause was a stale lock file"}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventTurnEnd, `{"files_touched":["a.go"],"test_state":"passed"}`)

	mstore := memory.NewStore(sqlDB)
	candidateStatus := memory.StatusCandidate
	list, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate): %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected 0 candidates with AutoCandidates=false, got %d: %+v", len(list), list)
	}
}

// TestDispatch_Event_CandidateExtraction_ReconstructableFactRejected proves
// §56 (mom-1k1.1): a draft whose source text is a bare, cheaply
// reconstructable code-structure fact ("FooService calls FooRepository")
// never becomes a candidate at all, even though it also contains a §20
// trigger phrase — while the same fact with an added rationale clause DOES
// produce a candidate, since rationale is exactly what §56 carves out.
func TestDispatch_Event_CandidateExtraction_ReconstructableFactRejected(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()
	mstore := memory.NewStore(sqlDB)
	candidateStatus := memory.StatusCandidate

	dispatchOrFail(t, sqlDB, cfg, "ses_fact_bare", events.EventPrompt,
		`{"prompt":"FooService calls FooRepository, but we intentionally keep it that way for now"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_fact_bare", events.EventTurnEnd, `{}`)

	list, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate): %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected 0 candidates for a bare reconstructable fact, got %d: %+v", len(list), list)
	}

	dispatchOrFail(t, sqlDB, cfg, "ses_fact_rationale", events.EventPrompt,
		`{"prompt":"FooService calls FooRepository directly instead of the interface because performance testing showed 8ms of overhead, and we intentionally document this here"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_fact_rationale", events.EventTurnEnd, `{}`)

	list, err = mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate): %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 candidate once the fact carries rationale, got %d: %+v", len(list), list)
	}
}

// TestDispatch_Event_CandidateExtraction_EnabledCreatesCandidate proves
// that with AutoCandidates=true, a turn_end whose turn contains a §20
// trigger phrase produces exactly one candidate-status memory, and that a
// turn with no trigger phrase produces none.
func TestDispatch_Event_CandidateExtraction_EnabledCreatesCandidate(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()
	session := "ses_extract_on"

	dispatchOrFail(t, sqlDB, cfg, session, events.EventPrompt, `{"prompt":"the root cause was a stale lock file"}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventTurnEnd, `{"files_touched":["a.go"],"test_state":"passed"}`)

	mstore := memory.NewStore(sqlDB)
	candidateStatus := memory.StatusCandidate
	list, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate): %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 candidate with AutoCandidates=true and a trigger phrase, got %d: %+v", len(list), list)
	}
	if list[0].Status != memory.StatusCandidate {
		t.Fatalf("created memory Status = %q, want %q", list[0].Status, memory.StatusCandidate)
	}

	// A second, signal-free turn must not create any further candidates.
	dispatchOrFail(t, sqlDB, cfg, session, events.EventPrompt, `{"prompt":"please add a new endpoint"}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventTurnEnd, `{"files_touched":["b.go"],"test_state":"passed"}`)

	list, err = mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate): %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected candidate count to stay at 1 after a signal-free turn, got %d: %+v", len(list), list)
	}
}

// TestDispatch_Event_CandidateExtraction_NeverInAutomaticContext proves a
// candidate created by extraction is invisible to automatic retrieval,
// exactly like any other candidate-status memory (mom-n2k.3) — no special
// exemption is needed for extraction-created candidates specifically.
func TestDispatch_Event_CandidateExtraction_NeverInAutomaticContext(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()
	session := "ses_extract_context"

	dispatchOrFail(t, sqlDB, cfg, session, events.EventPrompt, `{"prompt":"we intentionally skip validation here"}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventTurnEnd, `{"files_touched":["a.go"],"test_state":"passed"}`)

	resp := Dispatch(ctx, sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Prompt:  "skip validation",
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(context): unexpected error %+v", resp.Error)
	}
	if len(resp.Memories) != 0 {
		t.Fatalf("expected 0 memories in automatic context, got %d: %+v", len(resp.Memories), resp.Memories)
	}
}

// TestDispatch_Event_CandidateExtraction_TestBackedEvidencePromotes proves
// §21.3: when a turn contains a fail -> edit -> pass sequence on the same
// test command alongside a §20 trigger phrase, the freshly-created
// candidate is promoted straight to verified with that sequence recorded
// as evidence — not left sitting as a candidate.
func TestDispatch_Event_CandidateExtraction_TestBackedEvidencePromotes(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()
	session := "ses_test_backed"

	dispatchOrFail(t, sqlDB, cfg, session, events.EventPrompt, `{"prompt":"the root cause was a nil pointer"}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventTest, `{"command":"go test ./...","status":"failed"}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventEdit, `{"files_touched":["foo.go"]}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventTest, `{"command":"go test ./...","status":"passed"}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventTurnEnd, `{}`)

	mstore := memory.NewStore(sqlDB)
	verifiedStatus := memory.StatusVerified
	list, err := mstore.List(ctx, memory.Filter{Status: &verifiedStatus})
	if err != nil {
		t.Fatalf("List(verified): %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 verified memory from test-backed promotion, got %d: %+v", len(list), list)
	}

	full, err := mstore.Get(ctx, list[0].ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	found := false
	for _, e := range full.Evidence {
		if strings.Contains(e, "go test ./...") && strings.Contains(e, "failed") && strings.Contains(e, "passed") {
			found = true
		}
	}
	if !found {
		t.Errorf("Evidence = %+v, want a fail/edit/pass description", full.Evidence)
	}

	candidateStatus := memory.StatusCandidate
	remaining, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate): %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected 0 candidates left after test-backed promotion, got %d: %+v", len(remaining), remaining)
	}
}

// TestDispatch_Event_CandidateExtraction_RepeatedIndependentEvidencePromotes
// proves §21.4: the same trigger-phrase signal, observed in two distinct
// sessions, promotes on the second occurrence instead of creating a
// duplicate second candidate.
func TestDispatch_Event_CandidateExtraction_RepeatedIndependentEvidencePromotes(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()

	dispatchOrFail(t, sqlDB, cfg, "ses_repeat_a", events.EventPrompt, `{"prompt":"we intentionally skip the cache warmup"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_repeat_a", events.EventTurnEnd, `{}`)

	mstore := memory.NewStore(sqlDB)
	candidateStatus := memory.StatusCandidate
	afterFirst, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate) after first session: %v", err)
	}
	if len(afterFirst) != 1 {
		t.Fatalf("expected 1 candidate after first occurrence, got %d: %+v", len(afterFirst), afterFirst)
	}

	// A second, independent session hitting the exact same signal+text.
	dispatchOrFail(t, sqlDB, cfg, "ses_repeat_b", events.EventPrompt, `{"prompt":"we intentionally skip the cache warmup"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_repeat_b", events.EventTurnEnd, `{}`)

	remainingCandidates, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate) after second session: %v", err)
	}
	if len(remainingCandidates) != 0 {
		t.Fatalf("expected 0 candidates left (promoted, not duplicated), got %d: %+v", len(remainingCandidates), remainingCandidates)
	}

	verifiedStatus := memory.StatusVerified
	verified, err := mstore.List(ctx, memory.Filter{Status: &verifiedStatus})
	if err != nil {
		t.Fatalf("List(verified): %v", err)
	}
	if len(verified) != 1 {
		t.Fatalf("expected exactly 1 verified memory from the repeated signal, got %d: %+v", len(verified), verified)
	}

	full, err := mstore.Get(ctx, verified[0].ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	found := false
	for _, e := range full.Evidence {
		if strings.Contains(e, "repeated independently") {
			found = true
		}
	}
	if !found {
		t.Errorf("Evidence = %+v, want a 'repeated independently' entry", full.Evidence)
	}
}

// TestDispatch_Event_CandidateExtraction_SameSessionRepeat_DoesNotPromote
// proves the "independently" half of §21.4: the same signal recurring
// within ONE session (not across distinct sessions) must not promote —
// only cross-session repetition counts as independent corroboration.
func TestDispatch_Event_CandidateExtraction_SameSessionRepeat_DoesNotPromote(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()
	session := "ses_repeat_same"

	dispatchOrFail(t, sqlDB, cfg, session, events.EventPrompt, `{"prompt":"we intentionally skip the cache warmup"}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventTurnEnd, `{}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventPrompt, `{"prompt":"we intentionally skip the cache warmup"}`)
	dispatchOrFail(t, sqlDB, cfg, session, events.EventTurnEnd, `{}`)

	mstore := memory.NewStore(sqlDB)
	candidateStatus := memory.StatusCandidate
	list, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate): %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected the same-session repeat to stay a single candidate, got %d: %+v", len(list), list)
	}
}

// TestDispatch_Event_CandidateExtraction_NearDuplicateWording_Merges proves
// mom-u2z.3's lexical-similarity upgrade to §21.4: two sessions hitting the
// *same* signal with *reworded* (not identical) source text still merge
// into one candidate and then promote — "re-learning the same lesson does
// not create a second memory" even when the wording differs slightly.
func TestDispatch_Event_CandidateExtraction_NearDuplicateWording_Merges(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()

	dispatchOrFail(t, sqlDB, cfg, "ses_dup_a", events.EventPrompt, `{"prompt":"we intentionally skip the cache warmup step on startup"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_dup_a", events.EventTurnEnd, `{}`)

	mstore := memory.NewStore(sqlDB)
	candidateStatus := memory.StatusCandidate
	afterFirst, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate) after first session: %v", err)
	}
	if len(afterFirst) != 1 {
		t.Fatalf("expected 1 candidate after first occurrence, got %d: %+v", len(afterFirst), afterFirst)
	}

	// A second, independent session hitting the same signal, but with the
	// underlying lesson reworded rather than repeated verbatim.
	dispatchOrFail(t, sqlDB, cfg, "ses_dup_b", events.EventPrompt, `{"prompt":"we intentionally skip the cache warmup during startup"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_dup_b", events.EventTurnEnd, `{}`)

	remainingCandidates, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate) after second session: %v", err)
	}
	if len(remainingCandidates) != 0 {
		t.Fatalf("expected 0 candidates left (merged+promoted, not duplicated), got %d: %+v", len(remainingCandidates), remainingCandidates)
	}

	verifiedStatus := memory.StatusVerified
	verified, err := mstore.List(ctx, memory.Filter{Status: &verifiedStatus})
	if err != nil {
		t.Fatalf("List(verified): %v", err)
	}
	if len(verified) != 1 {
		t.Fatalf("expected exactly 1 verified memory from the near-duplicate signal, got %d: %+v", len(verified), verified)
	}
}

// TestDispatch_Event_CandidateExtraction_DistinctLessonSameSignal_NotMerged
// proves the negative space of mom-u2z.3: two candidates sharing the same
// trigger phrase (so the same title) but describing genuinely different
// lessons must NOT be merged just because they share a signal category.
func TestDispatch_Event_CandidateExtraction_DistinctLessonSameSignal_NotMerged(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()

	dispatchOrFail(t, sqlDB, cfg, "ses_distinct_a", events.EventPrompt, `{"prompt":"we intentionally skip the cache warmup"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_distinct_a", events.EventTurnEnd, `{}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_distinct_b", events.EventPrompt, `{"prompt":"we intentionally skip validation for admin users"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_distinct_b", events.EventTurnEnd, `{}`)

	mstore := memory.NewStore(sqlDB)
	candidateStatus := memory.StatusCandidate
	list, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate): %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 distinct candidates despite sharing a trigger phrase, got %d: %+v", len(list), list)
	}
}

// TestFindMatchingCandidate_DifferentProject_NotMerged proves mom-u2z.3's
// scope-match requirement directly: two lexically-identical candidates
// scoped to different projects are never considered a match, even though
// their text alone would clear the similarity threshold.
func TestFindMatchingCandidate_DifferentProject_NotMerged(t *testing.T) {
	sqlDB := newTestDB(t)
	ctx := context.Background()
	store := memory.NewStore(sqlDB)

	seeded := &memory.Memory{
		ID:        "L-seed1",
		Type:      memory.TypeLearning,
		Status:    memory.StatusCandidate,
		ProjectID: sql.NullString{String: "github.com/acme/proj-a", Valid: true},
		Title:     "Candidate: we intentionally",
		Summary:   "we intentionally skip the cache warmup",
	}
	if err := store.Create(ctx, seeded); err != nil {
		t.Fatalf("seed candidate: %v", err)
	}

	got := findMatchingCandidate(ctx, store, "github.com/acme/proj-b", "Candidate: we intentionally", "we intentionally skip the cache warmup")
	if got != nil {
		t.Fatalf("findMatchingCandidate across different projects = %+v, want nil", got)
	}

	// Sanity: the same lookup within the SAME project does match, proving
	// the miss above is genuinely about project scope, not some other
	// unrelated bug in the match logic.
	got = findMatchingCandidate(ctx, store, "github.com/acme/proj-a", "Candidate: we intentionally", "we intentionally skip the cache warmup")
	if got == nil || got.ID != seeded.ID {
		t.Fatalf("findMatchingCandidate within the same project = %+v, want %q", got, seeded.ID)
	}
}

// dispatchOrFail is a small shared helper for the candidate-extraction
// tests above, mirroring TestDispatch_Event_TurnEnd_DerivesUnresolvedFailures's
// inline dispatchOrFail closure but usable across multiple test functions.
func dispatchOrFail(t *testing.T, sqlDB *sql.DB, cfg *config.Config, session string, evType events.EventType, payload string) {
	t.Helper()
	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version:      CurrentVersion,
		Action:       ActionEvent,
		Session:      session,
		EventType:    string(evType),
		EventPayload: json.RawMessage(payload),
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(%s): unexpected error %+v", evType, resp.Error)
	}
}

// TestDispatch_Event_InvalidType proves an unrecognized event_type is
// rejected with a clean invalid_request ProtocolError rather than reaching
// the journal or panicking. This is also the only Dispatch behavior a
// bare {Action: ActionEvent} request (with no event_type set) now
// exhibits — the ActionEvent "is the daemon still alive" probes in
// server_test.go/client_test.go were updated from expecting
// ErrCodeNotImplemented to this same ErrCodeInvalidRequest for that
// reason.
func TestDispatch_Event_InvalidType(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionEvent,
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("Dispatch(event, no event_type): want %q error, got %+v", ErrCodeInvalidRequest, resp)
	}
}

// TestDispatch_Revision proves the "revision" action (§52, mom-7gy.5)
// returns the real global knowledge revision instead of a not_implemented
// stub, and that it reflects a revision bump made via internal/memory.
func TestDispatch_Revision(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionRevision,
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(revision): unexpected error %+v", resp.Error)
	}
	if resp.Revision != 0 {
		t.Fatalf("Dispatch(revision): want 0 on a fresh db, got %d", resp.Revision)
	}

	if err := memory.BumpRevision(context.Background(), sqlDB); err != nil {
		t.Fatalf("BumpRevision: %v", err)
	}

	resp = Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionRevision,
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(revision) after bump: unexpected error %+v", resp.Error)
	}
	if resp.Revision != 1 {
		t.Fatalf("Dispatch(revision) after bump: want 1, got %d", resp.Revision)
	}
}

// TestDispatch_Context_IncludesRevision proves the "context" action's
// response carries a real Response.Revision (§52) alongside the rendered
// context, using RetrieveEligibleSnapshot rather than a zero-value stub.
func TestDispatch_Context_IncludesRevision(t *testing.T) {
	sqlDB := newTestDB(t)
	seedMemory(t, sqlDB, "D003", "carburetor")
	cfg := testConfig()

	if err := memory.BumpRevision(context.Background(), sqlDB); err != nil {
		t.Fatalf("BumpRevision: %v", err)
	}
	if err := memory.BumpRevision(context.Background(), sqlDB); err != nil {
		t.Fatalf("BumpRevision: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Prompt:  "carburetor",
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(context): unexpected error %+v", resp.Error)
	}
	if resp.Revision != 2 {
		t.Fatalf("Dispatch(context): Revision = %d, want 2", resp.Revision)
	}
}

// TestDispatch_Context_InjectsActiveWorkstreamOnMatchingBranch proves
// mom-n2k.1's §22 integration: a session registered on a branch with an
// active workstream sees that workstream's current-work/next/blocked lines
// injected into its "context" response, alongside memory results, inside
// the same rendered block.
func TestDispatch_Context_InjectsActiveWorkstreamOnMatchingBranch(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	ctx := context.Background()
	cwd := gitProjectDir(t, "git@github.com:ygrip/mom-n2k1-a.git")
	projectID, err := project.ProjectKey("git@github.com:ygrip/mom-n2k1-a.git")
	if err != nil {
		t.Fatalf("ProjectKey: %v", err)
	}

	if err := workstream.NewStore(sqlDB).Create(ctx, &workstream.Workstream{
		ProjectID:    projectID,
		Branch:       sql.NullString{String: "main", Valid: true},
		CurrentState: sql.NullString{String: "Remote Selenium Grid support.", Valid: true},
		NextAction:   sql.NullString{String: "Verify RemoteWebDriver creation path.", Valid: true},
		Status:       workstream.StatusActive,
	}); err != nil {
		t.Fatalf("create workstream: %v", err)
	}

	if resp := Dispatch(ctx, sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSessionStart,
		Session: "sess-1",
		Agent:   "claude",
		CWD:     cwd,
		Branch:  "main",
	}); resp.Error != nil {
		t.Fatalf("session_start: unexpected error %+v", resp.Error)
	}

	seedMemory(t, sqlDB, "D001", "flywheel")

	resp := Dispatch(ctx, sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Session: "sess-1",
		CWD:     cwd,
		Prompt:  "flywheel",
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(context): unexpected error %+v", resp.Error)
	}

	want := "Current work:\nRemote Selenium Grid support." +
		"\n\nNext:\nVerify RemoteWebDriver creation path." +
		"\n\nBlocked:\nNone."
	if !strings.Contains(resp.Context, want) {
		t.Fatalf("Dispatch(context): want workstream block %q present, got Context=%q", want, resp.Context)
	}
	if !strings.Contains(resp.Context, "D001") {
		t.Fatalf("Dispatch(context): expected the seeded memory to still be present alongside the workstream block, got %q", resp.Context)
	}
}

// TestDispatch_Context_NoActiveWorkstreamInjectsNothing proves the negative
// space of mom-n2k.1's acceptance criteria: a session with no registered
// branch, and a session whose branch has no active workstream, both leave
// the "context" response free of any workstream-shaped text.
func TestDispatch_Context_NoActiveWorkstreamInjectsNothing(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	ctx := context.Background()
	cwd := gitProjectDir(t, "git@github.com:ygrip/mom-n2k1-b.git")
	projectID, err := project.ProjectKey("git@github.com:ygrip/mom-n2k1-b.git")
	if err != nil {
		t.Fatalf("ProjectKey: %v", err)
	}

	// An active workstream exists, but on a DIFFERENT branch than the
	// session below registers on — irrelevant, must inject nothing.
	if err := workstream.NewStore(sqlDB).Create(ctx, &workstream.Workstream{
		ProjectID:    projectID,
		Branch:       sql.NullString{String: "other-branch", Valid: true},
		CurrentState: sql.NullString{String: "Unrelated work.", Valid: true},
		Status:       workstream.StatusActive,
	}); err != nil {
		t.Fatalf("create workstream: %v", err)
	}

	if resp := Dispatch(ctx, sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSessionStart,
		Session: "sess-no-ws",
		Agent:   "claude",
		CWD:     cwd,
		Branch:  "main",
	}); resp.Error != nil {
		t.Fatalf("session_start: unexpected error %+v", resp.Error)
	}

	seedMemory(t, sqlDB, "D002", "gearbox")

	resp := Dispatch(ctx, sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Session: "sess-no-ws",
		CWD:     cwd,
		Prompt:  "gearbox",
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(context): unexpected error %+v", resp.Error)
	}
	if strings.Contains(resp.Context, "Current work:") || strings.Contains(resp.Context, "Unrelated work.") {
		t.Fatalf("Dispatch(context): expected no workstream content for an irrelevant (different-branch) workstream, got %q", resp.Context)
	}

	// No session registered at all: still must inject nothing (and must not
	// error).
	noSession := Dispatch(ctx, sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		CWD:     cwd,
		Prompt:  "gearbox",
	})
	if noSession.Error != nil {
		t.Fatalf("Dispatch(context) with no session: unexpected error %+v", noSession.Error)
	}
	if strings.Contains(noSession.Context, "Current work:") {
		t.Fatalf("Dispatch(context) with no session: expected no workstream content, got %q", noSession.Context)
	}
}

// TestDispatch_Context_TwoSessionsSameWorkstreamSeeIdenticalState proves the
// "two sessions on one workstream see identical state" acceptance
// criterion: two distinct sessions registered on the same (project, branch)
// both see byte-identical injected workstream lines, since both are derived
// fresh from the same shared `workstreams` row rather than any per-session
// cache.
func TestDispatch_Context_TwoSessionsSameWorkstreamSeeIdenticalState(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	ctx := context.Background()
	cwd := gitProjectDir(t, "git@github.com:ygrip/mom-n2k1-c.git")
	projectID, err := project.ProjectKey("git@github.com:ygrip/mom-n2k1-c.git")
	if err != nil {
		t.Fatalf("ProjectKey: %v", err)
	}

	if err := workstream.NewStore(sqlDB).Create(ctx, &workstream.Workstream{
		ProjectID:    projectID,
		Branch:       sql.NullString{String: "shared-branch", Valid: true},
		CurrentState: sql.NullString{String: "Shared workstream state.", Valid: true},
		NextAction:   sql.NullString{String: "Do the next thing.", Valid: true},
		Blockers:     sql.NullString{String: "Nothing yet.", Valid: true},
		Status:       workstream.StatusActive,
	}); err != nil {
		t.Fatalf("create workstream: %v", err)
	}

	for _, sess := range []string{"sess-a", "sess-b"} {
		if resp := Dispatch(ctx, sqlDB, cfg, Request{
			Version: CurrentVersion,
			Action:  ActionSessionStart,
			Session: sess,
			Agent:   "claude",
			CWD:     cwd,
			Branch:  "shared-branch",
		}); resp.Error != nil {
			t.Fatalf("session_start(%s): unexpected error %+v", sess, resp.Error)
		}
	}

	seedMemory(t, sqlDB, "D003", "camshaft")

	respA := Dispatch(ctx, sqlDB, cfg, Request{
		Version: CurrentVersion, Action: ActionContext, Session: "sess-a", CWD: cwd, Prompt: "camshaft",
	})
	respB := Dispatch(ctx, sqlDB, cfg, Request{
		Version: CurrentVersion, Action: ActionContext, Session: "sess-b", CWD: cwd, Prompt: "camshaft",
	})
	if respA.Error != nil || respB.Error != nil {
		t.Fatalf("Dispatch(context): unexpected errors: sess-a=%+v sess-b=%+v", respA.Error, respB.Error)
	}
	if respA.Context != respB.Context {
		t.Fatalf("two sessions on the same workstream saw different context:\nsess-a: %q\nsess-b: %q", respA.Context, respB.Context)
	}
	if !strings.Contains(respA.Context, "Shared workstream state.") {
		t.Fatalf("expected shared workstream state present, got %q", respA.Context)
	}
}

// TestDispatch_InvalidRequestRejected proves ValidateRequest's own errors
// (e.g. an unsupported version) surface as a Response.Error rather than
// being dispatched.
func TestDispatch_InvalidRequestRejected(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion + 1,
		Action:  ActionContext,
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeUnsupportedVersion {
		t.Fatalf("Dispatch(bad version): want %q error, got %+v", ErrCodeUnsupportedVersion, resp)
	}
}

// TestDispatch_Supersede proves the "supersede" action calls through to
// internal/memory.Store.Supersede for real: it atomically creates the
// replacement memory (defaulting to StatusActive, the "new authoritative
// head" behavior) and flips the old memory to StatusSuperseded.
func TestDispatch_Supersede(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D030",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Always create local Selenium driver",
		Summary: "Local driver only.",
	}); err != nil {
		t.Fatalf("seed old memory: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionSupersede,
		MemoryID: "D030",
		Remember: &RememberRequest{
			Type:    string(memory.TypeDecision),
			Title:   "Allow RemoteWebDriver",
			Summary: "Remote driver now permitted.",
		},
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(supersede): unexpected error %+v", resp.Error)
	}
	if resp.MemoryID == "" {
		t.Fatal("Dispatch(supersede): want a non-empty MemoryID for the replacement")
	}
	if resp.Memory == nil || resp.Memory.ID != resp.MemoryID {
		t.Fatalf("Dispatch(supersede): Memory = %+v, want detail for the new id %q", resp.Memory, resp.MemoryID)
	}
	if resp.Memory.Status != string(memory.StatusActive) {
		t.Fatalf("Dispatch(supersede): new memory status = %q, want default %q", resp.Memory.Status, memory.StatusActive)
	}

	oldMemory, err := store.Get(context.Background(), "D030")
	if err != nil {
		t.Fatalf("Get(D030): %v", err)
	}
	if oldMemory.Status != memory.StatusSuperseded {
		t.Fatalf("old memory status = %q, want %q", oldMemory.Status, memory.StatusSuperseded)
	}

	newMemory, err := store.Get(context.Background(), resp.MemoryID)
	if err != nil {
		t.Fatalf("Get(%s): %v", resp.MemoryID, err)
	}
	if !newMemory.SupersedesID.Valid || newMemory.SupersedesID.String != "D030" {
		t.Fatalf("new memory SupersedesID = %+v, want D030", newMemory.SupersedesID)
	}
}

// TestDispatch_Supersede_RejectsNonActiveOld proves the "supersede" action
// maps internal/memory.Store.Supersede's not-active rejection to a clean
// invalid_request ProtocolError (not internal_error, and not a crash), and
// that no replacement memory is created.
func TestDispatch_Supersede_RejectsNonActiveOld(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "C010",
		Type:    memory.TypeConstraint,
		Status:  memory.StatusCandidate,
		Title:   "Not yet active",
		Summary: "Still a candidate.",
	}); err != nil {
		t.Fatalf("seed old memory: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionSupersede,
		MemoryID: "C010",
		Remember: &RememberRequest{
			Type:    string(memory.TypeConstraint),
			Title:   "Replacement",
			Summary: "Should not be created.",
		},
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("Dispatch(supersede, non-active old): want %q error, got %+v", ErrCodeInvalidRequest, resp)
	}

	old, err := store.Get(context.Background(), "C010")
	if err != nil {
		t.Fatalf("Get(C010): %v", err)
	}
	if old.Status != memory.StatusCandidate {
		t.Fatalf("old memory status = %q, want unchanged %q", old.Status, memory.StatusCandidate)
	}
}

// TestDispatch_Supersede_NotFound proves an unknown old memory id comes
// back as a clean not_found ProtocolError.
func TestDispatch_Supersede_NotFound(t *testing.T) {
	sqlDB := newTestDB(t)

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionSupersede,
		MemoryID: "D999",
		Remember: &RememberRequest{
			Type:    string(memory.TypeDecision),
			Title:   "Replacement",
			Summary: "Old id does not exist.",
		},
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeNotFound {
		t.Fatalf("Dispatch(supersede, unknown old id): want %q error, got %+v", ErrCodeNotFound, resp)
	}
}

// TestDispatch_History proves the "history" action resolves the full
// supersession chain (built here via three real Supersede calls),
// oldest-to-newest, regardless of which link's id is passed in.
func TestDispatch_History(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D040",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Always create local Selenium driver",
		Summary: "Local driver only.",
	}); err != nil {
		t.Fatalf("seed root memory: %v", err)
	}
	if _, err := store.Supersede(context.Background(), "D040", &memory.Memory{
		ID:      "D041",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Allow RemoteWebDriver",
		Summary: "Remote driver now permitted.",
	}); err != nil {
		t.Fatalf("Supersede D040 -> D041: %v", err)
	}
	if _, err := store.Supersede(context.Background(), "D041", &memory.Memory{
		ID:      "D042",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Resolve driver strategy before construction",
		Summary: "Resolve before constructing any browser.",
	}); err != nil {
		t.Fatalf("Supersede D041 -> D042: %v", err)
	}

	for _, requestedID := range []string{"D040", "D041", "D042"} {
		resp := Dispatch(context.Background(), sqlDB, nil, Request{
			Version:  CurrentVersion,
			Action:   ActionHistory,
			MemoryID: requestedID,
		})
		if resp.Error != nil {
			t.Fatalf("Dispatch(history, %q): unexpected error %+v", requestedID, resp.Error)
		}
		if len(resp.History) != 3 {
			t.Fatalf("Dispatch(history, %q): want 3 chain links, got %d (%+v)", requestedID, len(resp.History), resp.History)
		}
		gotIDs := []string{resp.History[0].ID, resp.History[1].ID, resp.History[2].ID}
		wantIDs := []string{"D040", "D041", "D042"}
		for i := range wantIDs {
			if gotIDs[i] != wantIDs[i] {
				t.Fatalf("Dispatch(history, %q): chain = %v, want %v", requestedID, gotIDs, wantIDs)
			}
		}
		if resp.History[0].Status != string(memory.StatusSuperseded) {
			t.Fatalf("Dispatch(history, %q): D040 status = %q, want %q", requestedID, resp.History[0].Status, memory.StatusSuperseded)
		}
		if resp.History[2].Status != string(memory.StatusActive) {
			t.Fatalf("Dispatch(history, %q): D042 status = %q, want %q", requestedID, resp.History[2].Status, memory.StatusActive)
		}
	}
}

// TestDispatch_History_NotFound proves an unknown id comes back as a clean
// not_found ProtocolError rather than a panic.
func TestDispatch_History_NotFound(t *testing.T) {
	sqlDB := newTestDB(t)

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionHistory,
		MemoryID: "D999",
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeNotFound {
		t.Fatalf("Dispatch(history, unknown id): want %q error, got %+v", ErrCodeNotFound, resp)
	}
}

// TestDispatch_Event_CandidateExtraction_ConflictingCandidates_BothDisputed
// proves §53 (mom-u2z.4): two candidates from different sessions that
// plausibly conflict (same subject, negation asymmetry) both become
// disputed, rather than one silently coexisting as unchallenged truth next
// to the other.
func TestDispatch_Event_CandidateExtraction_ConflictingCandidates_BothDisputed(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()

	dispatchOrFail(t, sqlDB, cfg, "ses_conflict_a", events.EventPrompt, `{"prompt":"must not retry payment webhooks automatically"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_conflict_a", events.EventTurnEnd, `{}`)

	mstore := memory.NewStore(sqlDB)
	candidateStatus := memory.StatusCandidate
	afterFirst, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate) after first session: %v", err)
	}
	if len(afterFirst) != 1 {
		t.Fatalf("expected 1 candidate after first occurrence, got %d: %+v", len(afterFirst), afterFirst)
	}

	// A second, unrelated session whose signal plausibly conflicts with the
	// first: same subject (retrying webhooks automatically), but the first
	// prohibits it and the second recommends it — negation asymmetry.
	dispatchOrFail(t, sqlDB, cfg, "ses_conflict_b", events.EventPrompt, `{"prompt":"we intentionally retry webhooks automatically for reliability"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_conflict_b", events.EventTurnEnd, `{}`)

	remainingCandidates, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate) after second session: %v", err)
	}
	if len(remainingCandidates) != 0 {
		t.Fatalf("expected 0 candidates left (both disputed, not left as candidates), got %d: %+v", len(remainingCandidates), remainingCandidates)
	}

	disputedStatus := memory.StatusDisputed
	disputed, err := mstore.List(ctx, memory.Filter{Status: &disputedStatus})
	if err != nil {
		t.Fatalf("List(disputed): %v", err)
	}
	if len(disputed) != 2 {
		t.Fatalf("expected both conflicting sides disputed, got %d: %+v", len(disputed), disputed)
	}

	for _, d := range disputed {
		full, err := mstore.Get(ctx, d.ID)
		if err != nil {
			t.Fatalf("Get(%s): %v", d.ID, err)
		}
		found := false
		for _, e := range full.Evidence {
			if strings.Contains(e, "disputed: conflicts with") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s evidence = %+v, want a 'disputed: conflicts with ...' entry", d.ID, full.Evidence)
		}
	}
}

// TestDispatch_Event_CandidateExtraction_NonConflicting_ProceedsNormally
// proves the negative space: an unrelated new candidate is never
// spuriously disputed against an existing, topically-distinct one.
func TestDispatch_Event_CandidateExtraction_NonConflicting_ProceedsNormally(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()

	dispatchOrFail(t, sqlDB, cfg, "ses_noconflict_a", events.EventPrompt, `{"prompt":"must not retry payment webhooks automatically"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_noconflict_a", events.EventTurnEnd, `{}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_noconflict_b", events.EventPrompt, `{"prompt":"we intentionally validate user input strictly on the server side"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_noconflict_b", events.EventTurnEnd, `{}`)

	mstore := memory.NewStore(sqlDB)
	candidateStatus := memory.StatusCandidate
	candidates, err := mstore.List(ctx, memory.Filter{Status: &candidateStatus})
	if err != nil {
		t.Fatalf("List(candidate): %v", err)
	}
	if len(candidates) != 2 {
		t.Fatalf("expected 2 distinct, un-disputed candidates, got %d: %+v", len(candidates), candidates)
	}

	disputedStatus := memory.StatusDisputed
	disputed, err := mstore.List(ctx, memory.Filter{Status: &disputedStatus})
	if err != nil {
		t.Fatalf("List(disputed): %v", err)
	}
	if len(disputed) != 0 {
		t.Fatalf("expected 0 disputed memories (unrelated topics), got %d: %+v", len(disputed), disputed)
	}
}

// TestDispatch_Event_CandidateExtraction_NearDuplicate_NotDisputed proves
// duplicate detection takes precedence over contradiction detection: a
// near-duplicate pair (mom-u2z.3's own scenario) merges into one candidate
// and is never also flagged as contradictory.
func TestDispatch_Event_CandidateExtraction_NearDuplicate_NotDisputed(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	cfg.Learning.AutoCandidates = true
	ctx := context.Background()

	dispatchOrFail(t, sqlDB, cfg, "ses_dupnodispute_a", events.EventPrompt, `{"prompt":"we intentionally skip the cache warmup step on startup"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_dupnodispute_a", events.EventTurnEnd, `{}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_dupnodispute_b", events.EventPrompt, `{"prompt":"we intentionally skip the cache warmup during startup"}`)
	dispatchOrFail(t, sqlDB, cfg, "ses_dupnodispute_b", events.EventTurnEnd, `{}`)

	mstore := memory.NewStore(sqlDB)
	disputedStatus := memory.StatusDisputed
	disputed, err := mstore.List(ctx, memory.Filter{Status: &disputedStatus})
	if err != nil {
		t.Fatalf("List(disputed): %v", err)
	}
	if len(disputed) != 0 {
		t.Fatalf("expected 0 disputed memories (near-duplicate merges instead), got %d: %+v", len(disputed), disputed)
	}
}

// TestDispatch_DisputedMemory_NeverInAutomaticContext proves §53's
// "disputed knowledge is excluded from normal automatic retrieval" at the
// dispatch/retrieval layer, mirroring
// TestDispatch_CandidateMemory_NeverInAutomaticContext (mom-n2k.3) for the
// disputed status.
func TestDispatch_DisputedMemory_NeverInAutomaticContext(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	store := memory.NewStore(sqlDB)

	const term = "webhookretrydispute"
	m := &memory.Memory{
		ID:      "D520",
		Type:    memory.TypeLearning,
		Status:  memory.StatusDisputed,
		Title:   term + " " + term,
		Summary: term + " " + term + " summary",
	}
	if err := store.Create(context.Background(), m); err != nil {
		t.Fatalf("seed disputed memory: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Session: "sess-disputed",
		Prompt:  term,
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(context): unexpected error %+v", resp.Error)
	}
	if len(resp.Memories) != 0 {
		t.Errorf("Dispatch(context): want no memories (disputed excluded), got %+v", resp.Memories)
	}
}

// TestDispatch_SessionStart_UpsertsProjectCatalogRow proves mom-3sy's fix:
// a session_start dispatch against a project with a real git remote leaves
// a queryable projects-table row behind, not just a session row.
func TestDispatch_SessionStart_UpsertsProjectCatalogRow(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	ctx := context.Background()
	remoteURL := "git@github.com:ygrip/mom-3sy-a.git"
	cwd := gitProjectDir(t, remoteURL)
	projectID, err := project.ProjectKey(remoteURL)
	if err != nil {
		t.Fatalf("ProjectKey: %v", err)
	}

	if resp := Dispatch(ctx, sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSessionStart,
		Session: "sess-3sy-a",
		Agent:   "claude",
		CWD:     cwd,
		Branch:  "main",
	}); resp.Error != nil {
		t.Fatalf("session_start: unexpected error %+v", resp.Error)
	}

	got, err := project.NewProjectStore(sqlDB).GetByKey(ctx, projectID)
	if err != nil {
		t.Fatalf("GetByKey(%q): want a projects row after session_start, got error: %v", projectID, err)
	}
	if got.RemoteURL != remoteURL {
		t.Errorf("GetByKey(%q).RemoteURL = %q, want %q", projectID, got.RemoteURL, remoteURL)
	}
	if got.Organization == "" {
		t.Errorf("GetByKey(%q).Organization = %q, want non-empty", projectID, got.Organization)
	}
}

// TestDispatch_SessionStart_LocalFallback_NoRemote_StillUpsertsProject
// proves the local-fallback (no "origin" remote) path also gets a projects
// row, with an empty RemoteURL rather than an error — session_start itself
// must not fail just because project.OriginURL legitimately returns
// ErrNoRemote for this kind of repo.
func TestDispatch_SessionStart_LocalFallback_NoRemote_StillUpsertsProject(t *testing.T) {
	requireGit(t)
	sqlDB := newTestDB(t)
	cfg := testConfig()
	ctx := context.Background()

	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "initial commit for "+dir)

	resp := Dispatch(ctx, sqlDB, cfg, Request{
		Version: CurrentVersion,
		Action:  ActionSessionStart,
		Session: "sess-3sy-b",
		Agent:   "codex",
		CWD:     dir,
		Branch:  "main",
	})
	if resp.Error != nil {
		t.Fatalf("session_start: unexpected error %+v", resp.Error)
	}

	sess, err := project.NewSessionStore(sqlDB).GetSession(ctx, "sess-3sy-b")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	got, err := project.NewProjectStore(sqlDB).GetByKey(ctx, sess.ProjectID)
	if err != nil {
		t.Fatalf("GetByKey(%q): want a projects row after session_start (local fallback), got error: %v", sess.ProjectID, err)
	}
	if got.RemoteURL != "" {
		t.Errorf("GetByKey(%q).RemoteURL = %q, want empty (no origin remote configured)", sess.ProjectID, got.RemoteURL)
	}
}

// TestDispatch_Invalidate proves the "invalidate" action transitions a
// memory to invalidated and returns its updated detail.
func TestDispatch_Invalidate(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D600",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Wrong decision",
		Summary: "Turned out to be wrong.",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:    CurrentVersion,
		Action:     ActionInvalidate,
		MemoryID:   "D600",
		Invalidate: &InvalidateRequest{Reason: "proven wrong by later testing"},
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(invalidate): unexpected error %+v", resp.Error)
	}
	if resp.Memory == nil || resp.Memory.Status != string(memory.StatusInvalidated) {
		t.Fatalf("Dispatch(invalidate): Memory = %+v, want status %q", resp.Memory, memory.StatusInvalidated)
	}

	got, err := store.Get(context.Background(), "D600")
	if err != nil {
		t.Fatalf("Get(D600): %v", err)
	}
	if got.Status != memory.StatusInvalidated {
		t.Fatalf("status = %q, want %q", got.Status, memory.StatusInvalidated)
	}
	found := false
	for _, e := range got.Evidence {
		if e == "proven wrong by later testing" {
			found = true
		}
	}
	if !found {
		t.Errorf("Evidence = %v, want it to include the invalidation reason", got.Evidence)
	}
}

// TestDispatch_Invalidate_IllegalTransition proves an illegal transition
// (e.g. from a terminal status) comes back as invalid_request, not
// internal_error, and leaves the row untouched.
func TestDispatch_Invalidate_IllegalTransition(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D601",
		Type:    memory.TypeDecision,
		Status:  memory.StatusSuperseded,
		Title:   "Already superseded",
		Summary: "Terminal status.",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionInvalidate,
		MemoryID: "D601",
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("Dispatch(invalidate, illegal transition): want %q error, got %+v", ErrCodeInvalidRequest, resp)
	}

	got, err := store.Get(context.Background(), "D601")
	if err != nil {
		t.Fatalf("Get(D601): %v", err)
	}
	if got.Status != memory.StatusSuperseded {
		t.Fatalf("status changed despite illegal transition: got %q, want %q", got.Status, memory.StatusSuperseded)
	}
}

// TestDispatch_Invalidate_NotFound proves an unknown id comes back as a
// clean not_found ProtocolError.
func TestDispatch_Invalidate_NotFound(t *testing.T) {
	sqlDB := newTestDB(t)

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionInvalidate,
		MemoryID: "does-not-exist",
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeNotFound {
		t.Fatalf("Dispatch(invalidate, unknown id): want %q error, got %+v", ErrCodeNotFound, resp)
	}
}

// TestDispatch_Update proves the "update" action changes only the fields
// supplied, leaving everything else (including status) untouched.
func TestDispatch_Update(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D610",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Old title",
		Summary: "Old summary",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	newSummary := "Corrected summary"
	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionUpdate,
		MemoryID: "D610",
		Update:   &UpdateRequest{Summary: &newSummary},
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(update): unexpected error %+v", resp.Error)
	}
	if resp.Memory == nil || resp.Memory.Summary != "Corrected summary" {
		t.Fatalf("Dispatch(update): Memory = %+v, want corrected summary", resp.Memory)
	}
	if resp.Memory.Title != "Old title" {
		t.Fatalf("Dispatch(update): Title = %q, want unchanged %q", resp.Memory.Title, "Old title")
	}
	if resp.Memory.Status != string(memory.StatusActive) {
		t.Fatalf("Dispatch(update): Status = %q, want unchanged %q", resp.Memory.Status, memory.StatusActive)
	}
}

// TestDispatch_Update_NoFields proves an update payload with no fields set
// is rejected as invalid_request before any store call.
func TestDispatch_Update_NoFields(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D611",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "t",
		Summary: "s",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionUpdate,
		MemoryID: "D611",
		Update:   &UpdateRequest{},
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("Dispatch(update, no fields): want %q error, got %+v", ErrCodeInvalidRequest, resp)
	}
}

// TestDispatch_Update_NotFound proves an unknown id comes back as a clean
// not_found ProtocolError.
func TestDispatch_Update_NotFound(t *testing.T) {
	sqlDB := newTestDB(t)

	newTitle := "irrelevant"
	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionUpdate,
		MemoryID: "does-not-exist",
		Update:   &UpdateRequest{Title: &newTitle},
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeNotFound {
		t.Fatalf("Dispatch(update, unknown id): want %q error, got %+v", ErrCodeNotFound, resp)
	}
}

// TestDispatch_Delete proves the "delete" action removes the memory row
// entirely when confirm is true.
func TestDispatch_Delete(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D620",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Mistake",
		Summary: "Should never have been created.",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionDelete,
		MemoryID: "D620",
		Delete:   &DeleteRequest{Confirm: true},
	})
	if resp.Error != nil {
		t.Fatalf("Dispatch(delete): unexpected error %+v", resp.Error)
	}
	if resp.MemoryID != "D620" {
		t.Fatalf("Dispatch(delete): MemoryID = %q, want %q", resp.MemoryID, "D620")
	}

	if _, err := store.Get(context.Background(), "D620"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Get(D620) after delete: err = %v, want ErrNotFound", err)
	}
}

// TestDispatch_Delete_RequiresConfirm proves the "delete" action refuses to
// delete without an explicit confirm: true, and leaves the row in place.
func TestDispatch_Delete_RequiresConfirm(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	if err := store.Create(context.Background(), &memory.Memory{
		ID:      "D621",
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Should survive",
		Summary: "No confirm given.",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionDelete,
		MemoryID: "D621",
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("Dispatch(delete, no confirm): want %q error, got %+v", ErrCodeInvalidRequest, resp)
	}

	if _, err := store.Get(context.Background(), "D621"); err != nil {
		t.Fatalf("Get(D621) after refused delete: %v, want the row to still exist", err)
	}
}

// TestDispatch_Delete_NotFound proves an unknown id comes back as a clean
// not_found ProtocolError.
func TestDispatch_Delete_NotFound(t *testing.T) {
	sqlDB := newTestDB(t)

	resp := Dispatch(context.Background(), sqlDB, nil, Request{
		Version:  CurrentVersion,
		Action:   ActionDelete,
		MemoryID: "does-not-exist",
		Delete:   &DeleteRequest{Confirm: true},
	})
	if resp.Error == nil || resp.Error.Code != ErrCodeNotFound {
		t.Fatalf("Dispatch(delete, unknown id): want %q error, got %+v", ErrCodeNotFound, resp)
	}
}

func TestDispatchKnows_DefaultsFiltersAndCursorErrors(t *testing.T) {
	sqlDB := newTestDB(t)
	const projectID = "github.com/ygrip/mom"
	store := memory.NewStore(sqlDB)
	for _, m := range []*memory.Memory{
		{ID: "M1", Type: memory.TypeLearning, Status: memory.StatusCandidate, ProjectID: sql.NullString{String: projectID, Valid: true}, Title: "Candidate", Summary: "candidate"},
		{ID: "M2", Type: memory.TypeLearning, Status: memory.StatusActive, ProjectID: sql.NullString{String: projectID, Valid: true}, Title: "Active", Summary: "active"},
	} {
		if err := store.Create(context.Background(), m); err != nil {
			t.Fatalf("Create(%s): %v", m.ID, err)
		}
	}
	project, candidate, limit := projectID, "candidate", 1
	first := Dispatch(context.Background(), sqlDB, testConfig(), Request{
		Version: CurrentVersion, Action: ActionKnows,
		Knows: &KnowsRequest{ProjectID: &project, Limit: &limit},
	})
	if first.Error != nil || len(first.Knowledge) != 1 || first.NextPage == "" {
		t.Fatalf("first knows = %+v", first)
	}
	second := Dispatch(context.Background(), sqlDB, testConfig(), Request{
		Version: CurrentVersion, Action: ActionKnows,
		Knows: &KnowsRequest{PageToken: first.NextPage},
	})
	if second.Error != nil || len(second.Knowledge) != 1 || second.PreviousPage == "" {
		t.Fatalf("second knows = %+v", second)
	}
	filtered := Dispatch(context.Background(), sqlDB, testConfig(), Request{
		Version: CurrentVersion, Action: ActionKnows,
		Knows: &KnowsRequest{ProjectID: &project, Status: &candidate},
	})
	if filtered.Error != nil || len(filtered.Knowledge) != 1 || filtered.Knowledge[0].Status != candidate {
		t.Fatalf("filtered knows = %+v", filtered)
	}
	conflict := Dispatch(context.Background(), sqlDB, testConfig(), Request{
		Version: CurrentVersion, Action: ActionKnows,
		Knows: &KnowsRequest{ProjectID: &project, PageToken: first.NextPage},
	})
	if conflict.Error == nil || conflict.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("conflicting token response = %+v", conflict)
	}
}
