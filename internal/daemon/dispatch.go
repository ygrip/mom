// dispatch.go implements the daemon's request handling (mom-7gy.2): a pure
// function from a validated Request to a Response, built on top of the
// already-existing retrieval/memory/project stack (the same one cmd/mom's
// direct-to-DB CLI commands use). Serve's per-connection handler
// (server.go) is the only intended caller, but Dispatch takes no socket or
// connection state itself, so it is trivially testable on its own against
// a real, migrated sqlite db.
//
// Action coverage:
//
//   - "context"/"search"/"remember"/"get"/"history"/"supersede"/
//     "invalidate"/"update"/"delete" are fully implemented against the real
//     internal/retrieval, internal/memory, and internal/project packages.
//   - "session_start"/"session_end" are thin wrappers over
//     internal/project.SessionStore. Full session lifecycle semantics
//     (recovery import, workstream linkage, etc.) belong to a later task
//     (mom-7gy.4); this is deliberately minimal.
//   - "revision" (§52, mom-7gy.5) returns the current global knowledge
//     revision from internal/memory.GetRevision.
//   - "event" (§8.1, mom-1ck.4) journals a structured event via
//     internal/journal.Store.WriteEvent, with project_id reconstructed
//     from req.CWD the same way "context" does.
//
// Dispatch never panics: a top-level recover converts any unexpected panic
// from a handler into an internal_error Response rather than taking down
// the connection (or, if a caller ever ran handlers inline instead of in
// a goroutine, the whole daemon).
package daemon

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"mom/internal/candidate"
	"mom/internal/config"
	"mom/internal/events"
	"mom/internal/journal"
	"mom/internal/memory"
	"mom/internal/metrics"
	"mom/internal/project"
	"mom/internal/retrieval"
	"mom/internal/workstream"
)

// Well-known ProtocolError codes used by this file, on top of the ones
// already defined in protocol.go.
const (
	// ErrCodeNotImplemented marks an action that is recognized by the
	// protocol but has no server-side handler yet (event, revision).
	ErrCodeNotImplemented = "not_implemented"
	// ErrCodeInternal marks an unexpected failure while handling an
	// otherwise well-formed request (a DB error, a recovered panic, ...).
	ErrCodeInternal = "internal_error"
)

// Dispatch validates req and routes it to the handler for its Action,
// returning a Response ready to be written back to the client. It is safe
// to call directly in tests without any socket involved.
func Dispatch(ctx context.Context, db *sql.DB, cfg *config.Config, req Request) (resp Response) {
	defer func() {
		if r := recover(); r != nil {
			resp = NewErrorResponse(ErrCodeInternal, fmt.Sprintf("panic handling %q: %v", req.Action, r))
		}
	}()

	if err := ValidateRequest(req); err != nil {
		if pe, ok := err.(*ProtocolError); ok {
			return NewErrorResponse(pe.Code, pe.Message)
		}
		return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
	}

	switch req.Action {
	case ActionContext:
		return dispatchContext(ctx, db, cfg, req)
	case ActionSearch:
		return dispatchSearch(ctx, db, cfg, req)
	case ActionGet:
		return dispatchGet(ctx, db, req)
	case ActionHistory:
		return dispatchHistory(ctx, db, req)
	case ActionSupersede:
		return dispatchSupersede(ctx, db, req)
	case ActionInvalidate:
		return dispatchInvalidate(ctx, db, req)
	case ActionUpdate:
		return dispatchUpdate(ctx, db, req)
	case ActionDelete:
		return dispatchDelete(ctx, db, req)
	case ActionRemember:
		return dispatchRemember(ctx, db, req)
	case ActionSessionStart:
		return dispatchSessionStart(ctx, db, cfg, req)
	case ActionSessionEnd:
		return dispatchSessionEnd(ctx, db, req)
	case ActionRevision:
		return dispatchRevision(ctx, db)
	case ActionEvent:
		return dispatchEvent(ctx, db, cfg, req)
	case ActionHandoff:
		return dispatchHandoff(ctx, db, req)
	case ActionProjects:
		return dispatchProjects(ctx, db)
	case ActionSessionBlock:
		return dispatchSessionBlock(ctx, db, cfg, req)
	case ActionWorkstreamSet:
		return dispatchWorkstreamSet(ctx, db, req)
	case ActionKnows:
		return dispatchKnows(ctx, db, req)
	default:
		// ValidateRequest already rejects unknown actions above, so this is
		// unreachable in practice; kept as a defensive fallback rather than
		// a panic.
		return NewErrorResponse(ErrCodeUnknownAction, fmt.Sprintf("unknown action %q", req.Action))
	}
}

// detectScope derives a retrieval.RequestScope from cwd, the same way
// cmd/mom's commands derive one from os.Getwd() (see cmd/mom/common.go's
// currentProjectKey) — except the daemon takes cwd from the request rather
// than its own working directory, since one long-lived daemon serves
// clients running in many different working directories.
//
// An empty cwd (a client that did not send one, or does not have a
// meaningful one) is not an error: it simply yields the zero-value scope,
// which retrieval treats as "no known project/organization/component/
// workstream context".
func detectScope(ctx context.Context, db *sql.DB, cwd string) (retrieval.RequestScope, error) {
	if strings.TrimSpace(cwd) == "" {
		return retrieval.RequestScope{}, nil
	}

	store := project.NewLocalProjectStore(db)
	key, err := project.DetectProjectKeyWithFallback(ctx, store, cwd)
	if err != nil {
		return retrieval.RequestScope{}, fmt.Errorf("detect project for %q: %w", cwd, err)
	}
	return retrieval.RequestScope{
		ProjectID:    key,
		Organization: project.Organization(key),
	}, nil
}

// rankConfig maps the daemon's global config into a retrieval.RankConfig,
// mirroring cmd/mom/context.go and cmd/mom/search.go.
func rankConfig(cfg *config.Config) retrieval.RankConfig {
	return retrieval.RankConfig{
		MinimumScore: cfg.Context.MinimumScore,
		MaxMemories:  cfg.Context.MaxMemories,
	}
}

// effectiveConfig merges any per-project config overrides (§41, mom-6cz.6,
// `mom project set`) stored in project_config onto cfg, scoped to
// projectKey, so a project's override actually changes retrieval/behavior
// for that project only. An empty projectKey (no project detected for this
// request) returns cfg unchanged.
func effectiveConfig(ctx context.Context, db *sql.DB, cfg *config.Config, projectKey string) (*config.Config, error) {
	if projectKey == "" {
		return cfg, nil
	}
	merged, err := project.NewConfigOverrideStore(db).Effective(ctx, projectKey, *cfg)
	if err != nil {
		return nil, fmt.Errorf("load project config for %q: %w", projectKey, err)
	}
	return &merged, nil
}

// dispatchContext implements the "context" action (§43): rank and render
// memory for req.Prompt, scoped to the project detected from req.CWD. Per
// §52 ("each automatic retrieval records the revision it used"), it uses
// RetrieveEligibleSnapshot rather than RetrieveEligible directly so the
// response can also report the knowledge revision this context reflects —
// see that function's doc comment for the snapshot-capture approach and its
// documented limitations.
func dispatchContext(ctx context.Context, db *sql.DB, cfg *config.Config, req Request) Response {
	if strings.TrimSpace(req.Prompt) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "context requires a non-empty prompt")
	}

	scope, err := detectScope(ctx, db, req.CWD)
	if err != nil {
		return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
	}

	cfg, err = effectiveConfig(ctx, db, cfg, scope.ProjectID)
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, err.Error())
	}

	// Journal the prompt. This is the only place it can happen: UserPromptSubmit's whole interaction with the daemon is this
	// one "context" request, so a prompt that is not recorded here is not
	// recorded at all while the daemon is up — which is exactly what was
	// happening. internal/hooks/{claude,codex}.AdaptPrompt existed for
	// this and was called from nowhere, leaving candidate extraction
	// scanning for prose in a journal that only ever held command and
	// error strings.
	//
	// Best-effort, and deliberately before retrieval rather than after: a
	// journal write must not delay the context this request exists to
	// return, and must never fail it. journal.Store.WriteEvent redacts the
	// payload on the way in, so prompt text is subject to the same
	// treatment as any other event.
	journalPrompt(ctx, db, req, scope.ProjectID)

	start := time.Now()
	ranked, revision, err := retrieval.RetrieveEligibleSnapshot(ctx, db, retrieval.Query{Text: req.Prompt}, scope, time.Now(), rankConfig(cfg))
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("retrieve context: %v", err))
	}
	recordContextMetrics(ctx, db, time.Since(start), len(ranked))

	workstreamBlock := activeWorkstreamContext(ctx, db, scope.ProjectID, req.Session)
	history := sessionKey{db, req.Session}
	fresh, freshWorkstream := injections.unseen(history, ranked, workstreamBlock)
	rendered := retrieval.RenderWithWorkstream(fresh, freshWorkstream, cfg.Context.TargetTokens, cfg.Context.MaxTokens)

	// Render may drop trailing entries to fit the hard token budget, and
	// does not report which of its input results survived that trim, so
	// Memories is derived by checking which ranked memory ids actually
	// appear in the final rendered text (Render always includes a
	// memory's own ID verbatim in its entry — see renderEntry).
	var ids []string
	var shown []retrieval.RankedResult
	for _, r := range fresh {
		if strings.Contains(rendered, r.Memory.ID) {
			ids = append(ids, r.Memory.ID)
			shown = append(shown, r)
		}
	}
	if freshWorkstream != "" && !strings.Contains(rendered, freshWorkstream) {
		freshWorkstream = ""
	}
	injections.record(history, shown, freshWorkstream)

	tokens := estimateTokens(rendered)
	_ = metrics.Bump(ctx, db, "context_tokens_injected", int64(tokens))

	return Response{
		Context:  rendered,
		Memories: ids,
		Tokens:   tokens,
		Revision: revision,
	}
}

// activeWorkstreamContext resolves the §22/§54 workstream summary block for
// a "context" request, or "" if none applies. It is deliberately
// best-effort: sessionID being empty, the session never having been
// registered (e.g. a request made without a prior "session_start"), or no
// active workstream existing for that session's (project, branch) all
// resolve to "" (inject nothing) rather than an error — a missing
// workstream is an expected, common state, not a failure. Because the
// workstream row is looked up fresh from the shared `workstreams` table on
// every call (no per-session cache), two sessions sharing one active
// workstream always see identical, byte-for-byte state.
func activeWorkstreamContext(ctx context.Context, db *sql.DB, projectID, sessionID string) string {
	if sessionID == "" {
		return ""
	}

	sess, err := project.NewSessionStore(db).GetSession(ctx, sessionID)
	if err != nil || !sess.Branch.Valid || sess.Branch.String == "" {
		return ""
	}

	ws, err := workstream.NewStore(db).FindActiveByBranch(ctx, projectID, sess.Branch.String)
	if err != nil {
		return ""
	}
	return ws.FormatContext()
}

// recordContextMetrics records mom status's (§32) retrieval-latency and
// result-count diagnostics for one "context" dispatch. It is best-effort:
// metrics are a diagnostic, not a dependency, so a write failure here is
// deliberately swallowed rather than surfaced as a request error.
func recordContextMetrics(ctx context.Context, db *sql.DB, latency time.Duration, resultCount int) {
	_ = metrics.Observe(ctx, db, "retrieval_latency_ms", float64(latency.Milliseconds()))
	_ = metrics.Bump(ctx, db, "context_requests", 1)
	_ = metrics.Bump(ctx, db, "result_count", int64(resultCount))
	if resultCount == 0 {
		_ = metrics.Bump(ctx, db, "zero_result_count", 1)
	}
}

// dispatchRevision implements the "revision" action (§52): report the
// daemon's current global knowledge revision, via internal/memory.GetRevision.
func dispatchRevision(ctx context.Context, db *sql.DB) Response {
	revision, err := memory.GetRevision(ctx, db)
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("revision: %v", err))
	}
	return Response{Revision: revision}
}

// dispatchHandoff implements the "handoff" action (§25, §55, §58
// `mom_handoff`): the structured cross-agent handoff summary for
// req.Handoff's (project, branch), rendered via the exact same
// internal/workstream.BuildHandoff/Format `mom handoff` (cmd/mom/handoff.go)
// calls — so the MCP tool and the CLI command produce identical output for
// identical stored state, by construction rather than by convention.
//
// ProjectID is optional: when the caller omits it, it is resolved from
// req.CWD via detectScope, the same fallback dispatchWorkstreamSet uses. A
// project the caller does name is resolved onto the one stored key it can
// mean (resolveExplicitProject), and "*" is refused: a handoff belongs to
// one project and one branch.
func dispatchHandoff(ctx context.Context, db *sql.DB, req Request) Response {
	h := req.Handoff
	if h == nil {
		return NewErrorResponse(ErrCodeInvalidRequest, `handoff requires a "handoff" payload`)
	}

	projectID := strings.TrimSpace(h.ProjectID)
	switch {
	case projectID == project.AllProjects:
		return NewErrorResponse(ErrCodeInvalidRequest,
			`handoff summarizes one project at a time; "*" (all projects) is only supported by search`)
	case projectID != "":
		resolved, errResp := resolveExplicitProject(ctx, db, projectID)
		if errResp != nil {
			return *errResp
		}
		projectID = resolved
	default:
		scope, err := detectScope(ctx, db, req.CWD)
		if err != nil {
			return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
		}
		projectID = scope.ProjectID
	}
	if projectID == "" {
		return NewErrorResponse(ErrCodeInvalidRequest,
			"handoff could not determine a project from cwd; pass project explicitly (see mom_projects for valid project keys)")
	}

	view, err := workstream.BuildHandoff(ctx, db, projectID, h.Branch)
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("handoff: %v", err))
	}
	return Response{Handoff: view.Format(), Project: projectID}
}

// dispatchProjects implements the "projects" action (`mom_projects`): every
// distinct project mom holds memory for (internal/memory.Store.
// ListProjects), most recently active first — the value an agent reads to
// discover what --project/"project" value to pass to "search"/"context" for
// a project other than the one its own cwd resolves to.
func dispatchProjects(ctx context.Context, db *sql.DB) Response {
	projects, err := memory.NewStore(db).ListProjects(ctx)
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("projects: %v", err))
	}

	infos := make([]ProjectInfo, 0, len(projects))
	for _, p := range projects {
		infos = append(infos, ProjectInfo{
			ProjectID:    p.ProjectID,
			Organization: p.Organization,
			MemoryCount:  p.MemoryCount,
			LastActivity: p.LastActivity.UTC().Format(time.RFC3339),
		})
	}
	return Response{Projects: infos}
}

// dispatchKnows implements paginated project memory browsing. Unlike search,
// it deliberately exposes every lifecycle status by default and does not rank
// or retrieve memory bodies.
func dispatchKnows(ctx context.Context, db *sql.DB, req Request) Response {
	if req.Knows == nil {
		return NewErrorResponse(ErrCodeInvalidRequest, `knows requires a "knows" payload`)
	}
	in := req.Knows
	store := memory.NewStore(db)

	if in.PageToken != "" {
		if in.ProjectID != nil || in.Status != nil || in.Limit != nil {
			return NewErrorResponse(ErrCodeInvalidRequest, "knows: page_token cannot be combined with project_id, status, or limit")
		}
		page, err := store.Browse(ctx, memory.BrowseRequest{PageToken: in.PageToken})
		if err != nil {
			if errors.Is(err, memory.ErrInvalidPageToken) {
				return NewErrorResponse(ErrCodeInvalidRequest, fmt.Sprintf("knows: %v", err))
			}
			return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("knows: %v", err))
		}
		return knowsResponse(page)
	}

	projectID := ""
	explicitProject := in.ProjectID != nil
	if explicitProject {
		typed := strings.TrimSpace(*in.ProjectID)
		if typed == project.AllProjects {
			return NewErrorResponse(ErrCodeInvalidRequest,
				`knows browses one project at a time; "*" (all projects) is only supported by search`)
		}
		if typed != "" {
			resolved, errResp := resolveExplicitProject(ctx, db, typed)
			if errResp != nil {
				return *errResp
			}
			projectID = resolved
		}
	} else {
		scope, err := detectScope(ctx, db, req.CWD)
		if err != nil {
			return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
		}
		projectID = scope.ProjectID
	}
	if strings.TrimSpace(projectID) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "knows requires project_id or a detectable current project")
	}

	var status *memory.Status
	if in.Status != nil && *in.Status != "all" {
		candidate := memory.Status(*in.Status)
		if !candidate.Valid() {
			return NewErrorResponse(ErrCodeInvalidRequest, fmt.Sprintf("knows: unknown status %q", *in.Status))
		}
		status = &candidate
	}
	limit := 5
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit <= 0 {
		return NewErrorResponse(ErrCodeInvalidRequest, "knows: limit must be positive")
	}

	page, err := store.Browse(ctx, memory.BrowseRequest{ProjectID: projectID, Status: status, Limit: limit})
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("knows: %v", err))
	}
	resp := knowsResponse(page)
	if len(page.Items) == 0 && explicitProject {
		if projects, err := store.ListProjects(ctx); err == nil {
			keys := make([]string, len(projects))
			matched := false
			for i, p := range projects {
				keys[i] = p.ProjectID
				if project.KeyMatches(p.ProjectID, projectID) {
					matched = true
				}
			}
			if !matched {
				resp.SuggestedProjects = project.SuggestProjectKeys(projectID, keys)
			}
		}
	}
	return resp
}

func knowsResponse(page memory.BrowsePage) Response {
	knowledge := make([]KnowledgeResult, 0, len(page.Items))
	for _, item := range page.Items {
		knowledge = append(knowledge, KnowledgeResult{
			ID: item.ID, Title: item.Title, Status: string(item.Status),
		})
	}
	return Response{
		Knowledge: knowledge, NextPage: page.NextPage, PreviousPage: page.PreviousPage,
	}
}

// dispatchSearch implements the "search" action (§26): an ad hoc memory
// search over req.Prompt, with req.Search's fields applied as hard
// metadata filters (retrieval.Query's own filter fields) on top of
// retrieval.SearchWithStatus — the same scored/scoped path "context" uses
// for its default "latest" filter, widened to reach candidate/superseded
// memories when req.Search.Status asks for that (§25.1/§3.3, mom-5w5.6).
func dispatchSearch(ctx context.Context, db *sql.DB, cfg *config.Config, req Request) Response {
	if strings.TrimSpace(req.Prompt) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "search requires a non-empty prompt")
	}

	scope, err := detectScope(ctx, db, req.CWD)
	if err != nil {
		return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
	}

	cfg, err = effectiveConfig(ctx, db, cfg, scope.ProjectID)
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, err.Error())
	}

	q := retrieval.Query{Text: req.Prompt}
	statusFilter := retrieval.StatusFilterLatest
	allProjects := false
	if s := req.Search; s != nil {
		// An explicit project is the caller deliberately asking to search a
		// specific project, not necessarily the one its own cwd sits in --
		// so it governs ranking scope as well as the SQL filter (mom-6wv
		// follow-up: without this, ScopeScore still scored every result
		// against the cwd-derived scope and hard-excluded every match
		// outside it, defeating the filter's whole purpose for
		// cross-project search). It is also resolved first, onto the one
		// stored key it can mean: a bare repo name two projects share is
		// refused rather than silently reading both.
		//
		// "*" is the one way to read across projects without naming one.
		if typed := strings.TrimSpace(derefString(s.ProjectID)); typed == project.AllProjects {
			scope = retrieval.RequestScope{AllProjects: true}
			allProjects = true
		} else if typed != "" {
			resolved, errResp := resolveExplicitProject(ctx, db, typed)
			if errResp != nil {
				return *errResp
			}
			q.ProjectID = &resolved
			scope.ProjectID = resolved
			scope.Organization = ""
			if !project.IsHostless(resolved) {
				scope.Organization = project.Organization(resolved)
			}
		}
		q.Organization = s.Organization
		q.Component = s.Component
		q.WorkstreamID = s.WorkstreamID
		if s.Type != nil {
			t := memory.MemoryType(*s.Type)
			q.Type = &t
		}
		if s.Status != nil {
			if !retrieval.ValidStatusFilter(*s.Status) {
				return NewErrorResponse(ErrCodeInvalidRequest,
					fmt.Sprintf("search: unknown status filter %q (want all, candidate, superseded, or latest)", *s.Status))
			}
			statusFilter = retrieval.StatusFilter(*s.Status)
		}
	}

	// rc governs this call's actual result count: rankConfig(cfg)'s
	// MaxMemories is the server-wide default (usually 5), overridden below
	// when the caller supplies an explicit Limit, so `mom_search`'s "limit"
	// argument actually changes how many results come back instead of only
	// widening retrieval's SQL candidate-fetch cap (q.Limit) while the
	// final result count stayed silently pinned to the config default.
	rc := rankConfig(cfg)
	if s := req.Search; s != nil && s.Limit != nil {
		if *s.Limit <= 0 {
			return NewErrorResponse(ErrCodeInvalidRequest, "search: limit must be positive")
		}
		limit := retrieval.ClampExplicitLimit(*s.Limit)
		q.Limit = limit
		rc.MaxMemories = limit
	}

	ranked, err := retrieval.SearchWithStatus(ctx, db, q, scope, time.Now(), rc, statusFilter)
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("search: %v", err))
	}

	results := make([]SearchResult, 0, len(ranked))
	for _, r := range ranked {
		results = append(results, SearchResult{
			ID:      r.Memory.ID,
			Score:   r.CompositeScore,
			Title:   r.Memory.Title,
			Status:  string(r.Memory.Status),
			Summary: r.Memory.Summary,
		})
	}

	var broaderMatches int
	if len(results) == 0 && statusFilter == retrieval.StatusFilterLatest {
		if broader, err := retrieval.SearchWithStatus(ctx, db, q, scope, time.Now(), rankConfig(cfg), retrieval.StatusFilterAll); err == nil {
			broaderMatches = len(broader)
		}
	}

	var suggestedProjects []string
	if len(results) == 0 && !allProjects && req.Search != nil && req.Search.ProjectID != nil && strings.TrimSpace(*req.Search.ProjectID) != "" {
		if projects, err := memory.NewStore(db).ListProjects(ctx); err == nil {
			typed := *req.Search.ProjectID
			matched := false
			keys := make([]string, len(projects))
			for i, p := range projects {
				keys[i] = p.ProjectID
				if project.KeyMatches(p.ProjectID, typed) {
					matched = true
				}
			}
			if !matched {
				suggestedProjects = project.SuggestProjectKeys(typed, keys)
			}
		}
	}

	resp := Response{
		Results:           results,
		BroaderMatches:    broaderMatches,
		SuggestedProjects: suggestedProjects,
		Project:           scope.ProjectID,
	}
	if allProjects {
		resp.Project = project.AllProjects
	}
	return resp
}

// derefString returns *s, or "" for a nil pointer.
func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// resolveExplicitProject resolves a project value a caller typed -- as
// opposed to one detected from its working directory -- onto the one stored
// key it can mean (memory.Store.ResolveProject). It exists so every surface
// that accepts a typed project (search, knows, handoff, workstream_set)
// answers an ambiguous value the same way: with an error naming the
// candidates, never with a quiet pick. A value that matches nothing is not an
// error here; it comes back normalized, and each surface reports "nothing
// found" in its own terms.
func resolveExplicitProject(ctx context.Context, db *sql.DB, typed string) (string, *Response) {
	resolved, ambiguous, err := memory.NewStore(db).ResolveProject(ctx, typed)
	if err != nil {
		resp := NewErrorResponse(ErrCodeInternal, fmt.Sprintf("resolve project %q: %v", typed, err))
		return "", &resp
	}
	if len(ambiguous) > 0 {
		resp := NewErrorResponse(ErrCodeInvalidRequest, fmt.Sprintf(
			"project %q is ambiguous: it matches %s -- pass the full key (mom_projects lists them)",
			typed, strings.Join(ambiguous, ", ")))
		return "", &resp
	}
	return resolved, nil
}

// dispatchGet implements the "get" action (§25.2 `mom_get`): fetch one
// complete memory by id, including its body and evidence — the detail §15
// Progressive Retrieval deliberately withholds from automatic context and
// from "search"'s SearchResult rows. Unlike "context"/"search", this action
// is not scope- or eligibility-filtered: per §25's framing, MCP is where an
// agent deliberately reaches a specific memory it already knows the id of,
// so a candidate/superseded/disputed memory is fetchable here even though
// automatic retrieval would hide it.
func dispatchGet(ctx context.Context, db *sql.DB, req Request) Response {
	if strings.TrimSpace(req.MemoryID) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "get requires a non-empty memory_id")
	}

	store := memory.NewStore(db)
	m, err := store.Get(ctx, req.MemoryID)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return NewErrorResponse(ErrCodeNotFound, fmt.Sprintf("no memory with id %q", req.MemoryID))
		}
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("get %q: %v", req.MemoryID, err))
	}

	detail := toMemoryDetail(m)
	return Response{Memory: &detail}
}

// toMemoryDetail converts a real internal/memory.Memory row into the wire
// MemoryDetail shape, shared by "get" (one memory), "history" (a whole
// chain of them), and "supersede" (the newly created replacement).
func toMemoryDetail(m *memory.Memory) MemoryDetail {
	return MemoryDetail{
		ID:         m.ID,
		Type:       string(m.Type),
		Status:     string(m.Status),
		Title:      m.Title,
		Summary:    m.Summary,
		Body:       m.Body.String,
		Confidence: m.Confidence.String,
		Importance: m.Importance.String,
		Tags:       m.Tags,
		Evidence:   m.Evidence,
	}
}

// dispatchHistory implements the "history" action (§25.4 `mom_history`,
// §10 Supersession Model): resolve the full supersession chain containing
// req.MemoryID, oldest-to-newest, via internal/memory.Store.History. Like
// "get", this is not scope- or eligibility-filtered — mom_history is a
// deliberate, id-based lookup, not automatic retrieval.
func dispatchHistory(ctx context.Context, db *sql.DB, req Request) Response {
	if strings.TrimSpace(req.MemoryID) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "history requires a non-empty memory_id")
	}

	store := memory.NewStore(db)
	chain, err := store.History(ctx, req.MemoryID)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return NewErrorResponse(ErrCodeNotFound, fmt.Sprintf("no memory with id %q", req.MemoryID))
		}
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("history %q: %v", req.MemoryID, err))
	}

	history := make([]MemoryDetail, 0, len(chain))
	for _, m := range chain {
		history = append(history, toMemoryDetail(m))
	}
	return Response{History: history}
}

// supersedeNotActiveMarker is the distinctive substring of the error
// internal/memory.Store.Supersede returns when the old memory is not
// currently StatusActive (see supersede.go's rejection message: `old
// memory has status %q, must be %q to be superseded`). Supersede does not
// expose a dedicated sentinel error for this case, so it is matched by
// text here to map it to ErrCodeInvalidRequest (a caller-input problem)
// rather than lumping it in with ErrCodeInternal like a genuine DB
// failure.
const supersedeNotActiveMarker = "to be superseded"

// illegalTransitionMarker is the distinctive substring of the error
// internal/memory.Store.TransitionStatus (and InvalidateWithReason, which
// calls it) returns when a status transition is not legal per
// internal/memory/lifecycle.go's graph (see lifecycle.go's `Transition`:
// `fmt.Errorf("memory: illegal transition from %q to %q", from, to)`,
// further wrapped by TransitionStatus). Matched by text, the same way
// supersedeNotActiveMarker above is, to map it to ErrCodeInvalidRequest (a
// caller-input problem) rather than lumping it in with ErrCodeInternal.
const illegalTransitionMarker = "illegal transition"

// dispatchSupersede implements the "supersede" action (§25.5
// `mom_supersede`, §10 Supersession Model): atomically create a
// replacement memory from req.Remember and mark req.MemoryID (the old
// memory) superseded, via internal/memory.Store.Supersede. Field handling
// mirrors dispatchRemember exactly (type/title/summary required, status
// optionally overridden, project falling back to the scope detected from
// req.CWD) with one deliberate difference: a supersession's replacement
// defaults to StatusActive rather than StatusCandidate when Status is
// left unset, since it is — per cmd/mom/memory.go's newSupersedeCmd and
// §10 — meant to become the new authoritative head of the chain, not an
// unreviewed candidate.
func dispatchSupersede(ctx context.Context, db *sql.DB, req Request) Response {
	if strings.TrimSpace(req.MemoryID) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "supersede requires a non-empty memory_id (the old memory to replace)")
	}

	r := req.Remember
	if r == nil {
		return NewErrorResponse(ErrCodeInvalidRequest, `supersede requires a "remember" payload for the replacement memory`)
	}

	typ := memory.MemoryType(strings.ToLower(strings.TrimSpace(r.Type)))
	if !typ.Creatable() {
		return NewErrorResponse(ErrCodeInvalidRequest, fmt.Sprintf("invalid remember.type %q", r.Type))
	}
	if strings.TrimSpace(r.Title) == "" || strings.TrimSpace(r.Summary) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "supersede requires both title and summary for the replacement memory")
	}

	status := memory.StatusActive
	if s := memory.Status(strings.ToLower(strings.TrimSpace(r.Status))); s != "" && s.Valid() {
		status = s
	}

	store := memory.NewStore(db)
	old, err := store.Get(ctx, req.MemoryID)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return NewErrorResponse(ErrCodeNotFound, fmt.Sprintf("no memory with id %q", req.MemoryID))
		}
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("supersede %q: %v", req.MemoryID, err))
	}

	id, err := generateMemoryID(typ)
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("generate memory id: %v", err))
	}

	newMemory := &memory.Memory{
		ID:           id,
		Type:         typ,
		Status:       status,
		ProjectID:    nullString(r.ProjectID),
		Organization: nullString(r.Organization),
		Component:    nullString(r.Component),
		WorkstreamID: nullString(r.WorkstreamID),
		Title:        r.Title,
		Summary:      r.Summary,
		Body:         nullString(r.Body),
		Evidence:     r.Evidence,
	}
	newMemory.InheritScope(old)

	created, err := store.Supersede(ctx, req.MemoryID, newMemory)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return NewErrorResponse(ErrCodeNotFound, fmt.Sprintf("no memory with id %q", req.MemoryID))
		}
		if strings.Contains(err.Error(), supersedeNotActiveMarker) {
			return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
		}
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("supersede %q: %v", req.MemoryID, err))
	}

	detail := toMemoryDetail(created)
	return Response{MemoryID: created.ID, Memory: &detail, Project: created.ProjectID.String}
}

// dispatchInvalidate implements the "invalidate" action (§9, §53): mark a
// memory wrong (not merely out of date — that's "supersede"'s job) via
// internal/memory.Store.InvalidateWithReason, which optionally records
// req.Invalidate.Reason as evidence before transitioning the memory to
// invalidated. memory_id is validated before any store call is attempted,
// mirroring every other dispatch* function's validate-before-dispatch
// style in this file.
func dispatchInvalidate(ctx context.Context, db *sql.DB, req Request) Response {
	if strings.TrimSpace(req.MemoryID) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "invalidate requires a non-empty memory_id")
	}

	reason := ""
	if req.Invalidate != nil {
		reason = req.Invalidate.Reason
	}

	store := memory.NewStore(db)
	if err := store.InvalidateWithReason(ctx, req.MemoryID, reason); err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return NewErrorResponse(ErrCodeNotFound, fmt.Sprintf("no memory with id %q", req.MemoryID))
		}
		if strings.Contains(err.Error(), illegalTransitionMarker) {
			return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
		}
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("invalidate %q: %v", req.MemoryID, err))
	}

	m, err := store.Get(ctx, req.MemoryID)
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("invalidate %q: reload after invalidate: %v", req.MemoryID, err))
	}
	detail := toMemoryDetail(m)
	return Response{MemoryID: req.MemoryID, Memory: &detail}
}

// dispatchUpdate implements the "update" action: an in-place content
// correction to the memory named by req.MemoryID, loading the current row
// first via Store.Get and overwriting only the fields req.Update sets
// (nil fields are left untouched), then persisting via Store.Update. The
// memory's status, scope, type, and tags/evidence/supersession chain are
// never touched by this action.
func dispatchUpdate(ctx context.Context, db *sql.DB, req Request) Response {
	if strings.TrimSpace(req.MemoryID) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "update requires a non-empty memory_id")
	}
	u := req.Update
	if u == nil {
		return NewErrorResponse(ErrCodeInvalidRequest, `update requires an "update" payload with at least one field to change`)
	}
	if u.Title == nil && u.Summary == nil && u.Body == nil && u.Importance == nil &&
		u.Confidence == nil && u.Component == nil && u.WorkstreamID == nil {
		return NewErrorResponse(ErrCodeInvalidRequest, "update requires at least one field to change")
	}

	store := memory.NewStore(db)
	m, err := store.Get(ctx, req.MemoryID)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return NewErrorResponse(ErrCodeNotFound, fmt.Sprintf("no memory with id %q", req.MemoryID))
		}
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("update %q: %v", req.MemoryID, err))
	}

	if u.Title != nil {
		m.Title = *u.Title
	}
	if u.Summary != nil {
		m.Summary = *u.Summary
	}
	if u.Body != nil {
		m.Body = nullString(*u.Body)
	}
	if u.Importance != nil {
		m.Importance = nullString(strings.ToLower(strings.TrimSpace(*u.Importance)))
	}
	if u.Confidence != nil {
		m.Confidence = nullString(*u.Confidence)
	}
	if u.Component != nil {
		m.Component = nullString(*u.Component)
	}
	if u.WorkstreamID != nil {
		m.WorkstreamID = nullString(*u.WorkstreamID)
	}

	if err := store.UpdateContent(ctx, m); err != nil {
		return NewErrorResponse(ErrCodeInvalidRequest, fmt.Sprintf("update %q: %v", req.MemoryID, err))
	}

	detail := toMemoryDetail(m)
	return Response{MemoryID: m.ID, Memory: &detail}
}

// dispatchDelete implements the "delete" action: permanent, irreversible
// removal of the memory named by req.MemoryID via internal/memory.Store.
// Delete. req.Delete.Confirm must be explicitly true or the request is
// rejected before any deletion is attempted — there is no default-true
// fallback for an irreversible action.
func dispatchDelete(ctx context.Context, db *sql.DB, req Request) Response {
	if strings.TrimSpace(req.MemoryID) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "delete requires a non-empty memory_id")
	}
	if req.Delete == nil || !req.Delete.Confirm {
		return NewErrorResponse(ErrCodeInvalidRequest, `delete is irreversible and requires a "delete" payload with confirm: true (use invalidate for a recoverable correction)`)
	}

	store := memory.NewStore(db)
	if err := store.Delete(ctx, req.MemoryID); err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return NewErrorResponse(ErrCodeNotFound, fmt.Sprintf("no memory with id %q", req.MemoryID))
		}
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("delete %q: %v", req.MemoryID, err))
	}

	return Response{MemoryID: req.MemoryID}
}

// dispatchRemember implements the "remember" action (§8.2): create a
// durable memory from req.Remember. A missing --project (ProjectID) falls
// back to the project detected from req.CWD, mirroring
// cmd/mom/memory.go's newRememberCmd.
//
// r.Status is an optional override of the lifecycle status the new memory
// starts at: a valid, non-empty value is used as-is (e.g. "verified" for
// the §21.2 "explicit agent decision" promotion path); anything else
// (empty, unrecognized) falls back to the same "candidate" default this
// action always used, so existing callers that never set Status see no
// change in behavior.
func dispatchRemember(ctx context.Context, db *sql.DB, req Request) Response {
	r := req.Remember
	if r == nil {
		return NewErrorResponse(ErrCodeInvalidRequest, `remember requires a "remember" payload`)
	}

	typ := memory.MemoryType(strings.ToLower(strings.TrimSpace(r.Type)))
	if !typ.Creatable() {
		return NewErrorResponse(ErrCodeInvalidRequest, fmt.Sprintf("invalid remember.type %q", r.Type))
	}
	if strings.TrimSpace(r.Title) == "" || strings.TrimSpace(r.Summary) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, "remember requires both title and summary")
	}

	status := memory.StatusCandidate
	if s := memory.Status(strings.ToLower(strings.TrimSpace(r.Status))); s != "" && s.Valid() {
		status = s
	}

	projectID := r.ProjectID
	organization := r.Organization
	if projectID == "" {
		scope, err := detectScope(ctx, db, req.CWD)
		if err != nil {
			return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
		}
		projectID = scope.ProjectID
		organization = scope.Organization
	}

	id, err := generateMemoryID(typ)
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("generate memory id: %v", err))
	}

	m := &memory.Memory{
		ID:           id,
		Type:         typ,
		Status:       status,
		ProjectID:    nullString(projectID),
		Organization: nullString(organization),
		Component:    nullString(r.Component),
		WorkstreamID: nullString(r.WorkstreamID),
		Title:        r.Title,
		Summary:      r.Summary,
		Body:         nullString(r.Body),
		Evidence:     r.Evidence,
	}

	store := memory.NewStore(db)
	storedID, err := store.CreateUnlessDuplicate(ctx, m)
	if err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("remember: %v", err))
	}

	// Report the scope this actually landed in — see Response.Project for
	// why an unreported default is a problem worth a field.
	return Response{MemoryID: storedID, Project: m.ProjectID.String}
}

// dispatchSessionStart implements the "session_start" action as a
// thin wrapper over internal/project.SessionStore: it registers a session
// row for req.Session, scoped to the project detected from req.CWD. Full
// session lifecycle semantics (recovery import, cross-session continuity,
// ...) are mom-7gy.4's job; this only needs to record that a session
// started without conflicting with what that later task builds.
func dispatchSessionStart(ctx context.Context, db *sql.DB, cfg *config.Config, req Request) Response {
	if strings.TrimSpace(req.Session) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, `session_start requires "session"`)
	}

	scope, err := detectScope(ctx, db, req.CWD)
	if err != nil {
		return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
	}

	// Best-effort: record that this project was just seen in the projects
	// catalog (mom-3sy). A session starting is the natural "project seen"
	// moment, and doing it here (rather than in detectScope, which every
	// dispatch call goes through) avoids paying for an extra `git remote
	// get-url origin` subprocess on every context/search/remember request.
	// A failure here (including the expected ErrNoRemote for local-fallback
	// projects, which just leaves remoteURL empty) must never fail session
	// start itself, matching this file's existing metrics.Bump/Observe
	// best-effort style.
	if scope.ProjectID != "" {
		remoteURL, _ := project.OriginURL(req.CWD)
		_, _ = project.NewProjectStore(db).UpsertSeen(ctx, scope.ProjectID, scope.Organization, remoteURL)
	}

	// A new, resumed or compacted session no longer holds what it was given.
	injections.forget(sessionKey{db, req.Session})

	store := project.NewSessionStore(db)
	if err := store.StartSession(ctx, req.Session, req.Agent, scope.ProjectID, req.Branch); err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("session_start: %v", err))
	}

	// The session-open block rides back on the same response rather than
	// costing the hook a second round trip. It is built after
	// StartSession deliberately: a failure to register the session is a
	// real error and should surface as one, whereas the block is
	// best-effort context and must never turn a successful session start
	// into a failed one. An empty string is a normal outcome — see
	// buildSessionOpenBlock.
	return Response{
		SessionID: req.Session,
		Context:   buildSessionOpenBlock(ctx, db, scope, req.Branch, cfg),
	}
}

// dispatchSessionBlock returns the session-open [MOM] block for req's
// scope without touching session state. It is the read-only half of
// "session_start": same block, no INSERT, so a caller that already has a
// registered session (PreCompact) can ask for it again.
func dispatchSessionBlock(ctx context.Context, db *sql.DB, cfg *config.Config, req Request) Response {
	scope, err := detectScope(ctx, db, req.CWD)
	if err != nil {
		return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
	}
	// PreCompact asks for this block just before the context is summarized.
	injections.forget(sessionKey{db, req.Session})
	return Response{Context: buildSessionOpenBlock(ctx, db, scope, req.Branch, cfg)}
}

// dispatchSessionEnd implements the "session_end" action (§16.5): finalize
// the session named by req.Session. See dispatchSessionStart's doc comment
// for the same "thin wrapper, mom-7gy.4 owns the full lifecycle" scoping
// note.
func dispatchSessionEnd(ctx context.Context, db *sql.DB, req Request) Response {
	if strings.TrimSpace(req.Session) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest, `session_end requires "session"`)
	}

	injections.forget(sessionKey{db, req.Session})

	store := project.NewSessionStore(db)
	if err := store.EndSession(ctx, req.Session); err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("session_end: %v", err))
	}
	return Response{SessionID: req.Session}
}

// dispatchEvent implements the "event" action (§8.1 Event journal, mom-1ck.4):
// journal one structured internal/events.Event via internal/journal.Store.
// req.EventType/EventPayload carry the event's type and agent-neutral
// payload — every hook adapter (internal/hooks/claude,
// internal/hooks/codex) builds these via internal/events' NewXEvent
// constructors before sending them here. project_id is not trusted from
// the client; it is reconstructed from req.CWD via detectScope, exactly
// the same helper and pattern dispatchContext/dispatchRemember already use
// — the daemon is the single long-lived process serving clients from many
// different working directories, so project detection belongs here, not
// on the client side.
func dispatchEvent(ctx context.Context, db *sql.DB, cfg *config.Config, req Request) Response {
	typ := events.EventType(req.EventType)
	if !typ.Valid() {
		return NewErrorResponse(ErrCodeInvalidRequest, fmt.Sprintf("invalid event_type %q", req.EventType))
	}

	scope, err := detectScope(ctx, db, req.CWD)
	if err != nil {
		return NewErrorResponse(ErrCodeInvalidRequest, err.Error())
	}

	var payload map[string]interface{}
	if len(req.EventPayload) > 0 {
		if err := json.Unmarshal(req.EventPayload, &payload); err != nil {
			return NewErrorResponse(ErrCodeInvalidRequest, fmt.Sprintf("invalid event_payload: %v", err))
		}
	}
	if payload == nil {
		payload = map[string]interface{}{}
	}

	ts := time.Now().UTC()
	store := journal.NewStore(db)

	if typ == events.EventTurnEnd && strings.TrimSpace(req.Session) != "" {
		turnEvents, err := eventsSinceLastTurnEnd(ctx, store, req.Session)
		if err == nil {
			payload["unresolved_failures"] = unresolvedFailures(turnEvents)
			// Candidate extraction (§20, mom-u2z.1) is off by default and,
			// even when enabled, runs only here — at the turn boundary —
			// never from PostToolUse's per-edit event recording. A
			// best-effort pass: extraction/creation errors are swallowed,
			// exactly like the unresolved_failures lookup above, since
			// neither may block journaling the turn_end event itself
			// (§17 fail-open).
			if cfg != nil && cfg.Learning.AutoCandidates {
				createCandidates(ctx, db, turnEvents, scope.ProjectID, req.Session)
			}
		}
		// A lookup failure here must not block journaling the turn_end
		// event itself (§17 fail-open) — payload's unresolved_failures
		// simply stays whatever the client sent (typically nil), and no
		// extraction is attempted.
	}

	ev := events.Event{
		Type:      typ,
		SessionID: req.Session,
		ProjectID: scope.ProjectID,
		Timestamp: ts,
		Payload:   payload,
	}

	if err := store.WriteEvent(ctx, ev); err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("event: %v", err))
	}

	// Evaluated after the event is durably journaled, and never able to
	// fail this request: the nudge is a side channel riding on a write
	// that has already succeeded.
	return Response{Nudge: captureNudge(ctx, store, req.Session, typ, scope.ProjectID, ts)}
}

// journalPrompt records req's prompt as an EventPrompt, best-effort.
//
// A missing session is the one case worth skipping outright rather than
// writing: an event with no session cannot be grouped into a turn, so it
// is invisible to every consumer (eventsSinceLastTurnEnd, candidate
// extraction) while still costing a row.
func journalPrompt(ctx context.Context, db *sql.DB, req Request, projectID string) {
	if strings.TrimSpace(req.Session) == "" {
		return
	}
	ev := events.Event{
		Type:      events.EventPrompt,
		SessionID: req.Session,
		ProjectID: projectID,
		Timestamp: time.Now().UTC(),
		Payload:   map[string]interface{}{"prompt": req.Prompt},
	}
	_ = journal.NewStore(db).WriteEvent(ctx, ev)
}

// eventsSinceLastTurnEnd returns session's journaled events since its most
// recent prior turn_end (or since the session's first event, if this is
// its first turn) — the current turn's own activity, not yet including the
// turn_end event about to be journaled for it. Shared by
// unresolvedFailures and createCandidates, both of which only care about
// this one turn's window, not the session's whole history.
func eventsSinceLastTurnEnd(ctx context.Context, store *journal.Store, session string) ([]events.Event, error) {
	all, err := store.ListBySession(ctx, session)
	if err != nil {
		return nil, err
	}

	start := 0
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Type == events.EventTurnEnd {
			start = i + 1
			break
		}
	}
	return all[start:], nil
}

// unresolvedFailures derives the "unresolved failures" list for a turn_end
// event (§16.4) from turnEvents: every tool_failure in the turn, formatted
// as "tool: reason". This is a best-effort signal, not a
// resolution-tracking system — a later successful retry of the same tool
// is not detected, so a failure stays "unresolved" for the turn it
// occurred in even if immediately fixed.
func unresolvedFailures(turnEvents []events.Event) []string {
	var failures []string
	for _, ev := range turnEvents {
		if ev.Type != events.EventToolFailure {
			continue
		}
		tool, _ := ev.Payload["tool"].(string)
		reason, _ := ev.Payload["reason"].(string)
		failures = append(failures, fmt.Sprintf("%s: %s", tool, reason))
	}
	return failures
}

// createCandidates runs candidate.Extract over turnEvents (§20, mom-u2z.1)
// and creates one memory.StatusCandidate row per Draft, then applies two of
// §21's Promotion Rules automatically where the same turn's events already
// qualify: test-backed evidence (§21.3) and repeated independent evidence
// (§21.4). The other three paths (§21.1 explicit user instruction, §21.2
// explicit agent decision, §21.5 manual review) are served elsewhere —
// §21.2 by dispatchRemember's existing status override, §21.1/§21.5 by
// memory.Store.PromoteWithEvidence, called directly by whatever surface a
// later task (mom-u2z.5) exposes for them — this function only handles the
// two paths that can be detected from a turn's own journaled events.
//
// It is only called when config.Learning.AutoCandidates is true — the
// caller checks the gate before calling this at all, so no work happens
// (not even a scan) when the feature is disabled. Every error here is
// swallowed: extraction and promotion are a best-effort side channel that
// must never affect the turn_end event journaling it rides along with
// (§17 fail-open). A created candidate is never auto-injected into
// automatic context, since AutomaticRetrievalEligible already excludes
// candidate-status memory (mom-n2k.3) — no further exemption is needed
// here, and that stays true even after this function promotes one to
// verified, since verified is exactly the status automatic retrieval does
// include.
func createCandidates(ctx context.Context, db *sql.DB, turnEvents []events.Event, projectID, sessionID string) {
	drafts := candidate.Extract(turnEvents)
	if len(drafts) == 0 {
		return
	}

	store := memory.NewStore(db)
	testEvidence := candidate.TestBackedEvidence(turnEvents)

	for _, d := range drafts {
		// §56 (mom-1k1.1): a draft that merely restates a cheaply
		// reconstructable source fact (e.g. "FooService calls
		// FooRepository") with no rationale/constraint/historical-experience
		// signal is never persisted at all — not created and then
		// invalidated, simply skipped, exactly like an unrecognized event
		// type is skipped elsewhere in this codebase.
		if candidate.IsReconstructableFact(d.Source) {
			continue
		}

		title := "Candidate: " + d.Signal
		signalEvidence := fmt.Sprintf("signal %q in %s event (session %s)", d.Signal, d.EventType, sessionID)

		if existing := findMatchingCandidate(ctx, store, projectID, title, d.Source); existing != nil {
			if hasEvidenceFromOtherSession(existing, sessionID) {
				// §21.4: this exact signal was already recorded as a
				// candidate from a different session — a second,
				// independent occurrence is evidence enough to promote
				// rather than leave a growing pile of duplicate candidates.
				_ = store.PromoteWithEvidence(ctx, existing.ID, "repeated independently: "+signalEvidence)
				continue
			}
			_ = store.AddEvidence(ctx, existing.ID, signalEvidence)
			continue
		}

		id, err := generateMemoryID(memory.TypeLearning)
		if err != nil {
			continue
		}
		m := &memory.Memory{
			ID:        id,
			Type:      memory.TypeLearning,
			Status:    memory.StatusCandidate,
			ProjectID: nullString(projectID),
			Title:     title,
			Summary:   d.Source,
			Evidence:  []string{signalEvidence},
		}
		if err := store.Create(ctx, m); err != nil {
			continue
		}

		// §53 (mom-u2z.4): a fresh candidate that plausibly contradicts an
		// existing candidate/verified/active memory in the same project is
		// disputed immediately, alongside whatever it conflicts with —
		// never left to silently coexist as unchallenged truth next to a
		// competing claim. This check only runs when findMatchingCandidate
		// above found no duplicate, so a duplicate is always merged rather
		// than ever being considered for a contradiction it cannot be (see
		// candidate.IsContradictory's doc: the same overlap band never
		// satisfies both checks).
		if conflict := findContradictingMemory(ctx, store, projectID, id, m.Summary); conflict != nil {
			reason := fmt.Sprintf("conflicts with %s (%s)", conflict.ID, conflict.Title)
			_ = store.MarkDisputed(ctx, id, conflict.ID, reason)
			continue
		}

		if testEvidence != "" {
			// §21.3: a fail -> change -> pass sequence elsewhere in this
			// same turn corroborates the signal strongly enough to promote
			// the freshly-created candidate immediately.
			_ = store.PromoteWithEvidence(ctx, id, testEvidence)
		}
	}
}

// findContradictingMemory looks for an existing memory in the same project
// (candidate, verified, or active status — a fresh candidate can plausibly
// conflict with something already promoted, not just with another
// candidate) whose summary is a plausible conflict with summary per
// candidate.IsContradictory (§53), excluding excludeID (the fresh candidate
// itself, once already created, must not be compared against itself).
// Scoped to memory.TypeLearning, matching every candidate this package
// creates — a conflict against a non-learning memory type is out of scope
// for this MVP pass, the same proportionate limitation
// candidate.IsContradictory's own doc comment already accepts.
func findContradictingMemory(ctx context.Context, store *memory.Store, projectID, excludeID, summary string) *memory.Memory {
	typ := memory.TypeLearning
	for _, status := range []memory.Status{memory.StatusCandidate, memory.StatusVerified, memory.StatusActive} {
		st := status
		filter := memory.Filter{Type: &typ, Status: &st}
		if projectID != "" {
			pid := projectID
			filter.ProjectID = &pid
		}
		candidates, err := store.List(ctx, filter)
		if err != nil {
			continue
		}
		for _, c := range candidates {
			if c.ID == excludeID || c.ProjectID.String != projectID {
				continue
			}
			if !candidate.IsContradictory(c.Summary, summary) {
				continue
			}
			full, err := store.Get(ctx, c.ID)
			if err != nil {
				continue
			}
			return full
		}
	}
	return nil
}

// findMatchingCandidate looks for an existing candidate-status memory of
// type learning, scoped to projectID (§58 M6 "duplicate detection"'s scope
// match — the only scope field a candidate carries today, per
// createCandidates below, so scope match reduces to project equality in
// practice), whose title exactly matches title (the same trigger phrase —
// title is always "Candidate: "+signal, drawn from candidate.TriggerPhrases'
// small fixed set, so an exact match here is cheap and precise) and whose
// summary is a near-duplicate of summary per candidate.IsDuplicateText
// (mom-u2z.3's lexical-similarity check) — i.e. the same signal already
// produced a candidate for essentially the same underlying lesson, even if
// the exact source wording differs. Two candidates sharing a title but with
// dissimilar summaries (e.g. two different "must not" lessons) are NOT a
// match, so distinct lessons in the same project are never merged.
func findMatchingCandidate(ctx context.Context, store *memory.Store, projectID, title, summary string) *memory.Memory {
	status := memory.StatusCandidate
	typ := memory.TypeLearning
	filter := memory.Filter{Type: &typ, Status: &status}
	// project_id is stored NULL (not "") for an undetected project (see
	// nullString), and Filter's "project_id = ?" comparison never matches
	// NULL via SQL equality — so only add the condition when there is an
	// actual project to filter on, matching how the row itself was stored.
	if projectID != "" {
		pid := projectID
		filter.ProjectID = &pid
	}
	candidates, err := store.List(ctx, filter)
	if err != nil {
		return nil
	}
	for _, c := range candidates {
		if c.ProjectID.String != projectID || c.Title != title {
			continue
		}
		if !candidate.IsDuplicateText(c.Summary, summary) {
			continue
		}
		full, err := store.Get(ctx, c.ID)
		if err != nil {
			continue
		}
		return full
	}
	return nil
}

// hasEvidenceFromOtherSession reports whether m already carries an
// evidence entry recorded from a session other than sessionID, per the
// "(session <id>)" marker createCandidates embeds in every signal-evidence
// string it writes. It is the "independently" test in §21.4's "same
// learning appears independently across multiple sessions."
func hasEvidenceFromOtherSession(m *memory.Memory, sessionID string) bool {
	marker := fmt.Sprintf("(session %s)", sessionID)
	for _, e := range m.Evidence {
		if strings.Contains(e, "(session ") && !strings.Contains(e, marker) {
			return true
		}
	}
	return false
}

// estimateTokens is a deliberately crude ~4-chars-per-token approximation,
// used only to populate Response.Tokens for the "context" action. It is
// intentionally not shared with internal/retrieval's own unexported
// estimateTokens (which backs Render's hard-budget enforcement) — this one
// exists purely to report a number back to the client, not to make any
// budgeting decision, so an approximate, good-enough figure is fine.
func estimateTokens(s string) int {
	if s == "" {
		return 0
	}
	return (len(s) + 3) / 4
}

// nullString wraps s as a valid sql.NullString, or an invalid (NULL) one
// when s is empty — the same convention cmd/mom/memory.go uses.
func nullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

// memoryIDPrefixes maps each memory type to the letter its auto-generated
// ids are prefixed with, mirroring cmd/mom/memory.go's own table (kept as a
// separate copy rather than an import since cmd/mom is package main and not
// importable).
var memoryIDPrefixes = map[memory.MemoryType]string{
	memory.TypeDecision:         "D",
	memory.TypeConstraint:       "C",
	memory.TypeLearning:         "L",
	memory.TypeAntiPattern:      "A",
	memory.TypeConvention:       "V",
	memory.TypeRejectedApproach: "R",
	memory.TypeWorkstreamState:  "W",
}

// generateMemoryID builds a random, collision-resistant id for typ: its
// letter prefix (memoryIDPrefixes) followed by 4 bytes of crypto/rand
// entropy, hex-encoded (e.g. "D-3f9a1c2b").
func generateMemoryID(typ memory.MemoryType) (string, error) {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate memory id: %w", err)
	}
	prefix := memoryIDPrefixes[typ]
	if prefix == "" {
		prefix = "M"
	}
	return prefix + "-" + hex.EncodeToString(buf), nil
}
