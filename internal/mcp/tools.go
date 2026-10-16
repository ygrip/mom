package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"mom/internal/daemon"
	"mom/internal/project"
)

// processCWD returns the mom MCP server process's own working directory, or
// "" if it can't be resolved. It is sent as daemon.Request.CWD by any tool
// handler whose action derives project/organization scope from it
// (dispatchRemember/dispatchSearch's detectScope call) — mirroring
// cmd/mom/common.go's currentProjectKey, which resolves the same way for
// every non-MCP command. Without this, an MCP tool call with no explicit
// project_id/project gets the zero-value scope (detectScope's documented
// behavior for an empty cwd), i.e. ScopeGlobal — the most heavily
// discounted scope tier (mom-q6m).
func processCWD() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return cwd
}

// resolveCWD returns dir if the caller supplied one, else the MCP server
// process's own cwd (processCWD). Mirrors cmd/mom/common.go's
// currentProjectKey fallback behavior, letting a caller in a different repo
// than the server's launch directory get correct project detection.
func resolveCWD(dir string) string {
	if strings.TrimSpace(dir) != "" {
		return dir
	}
	return processCWD()
}

// stringOrEmpty dereferences s, or returns "" if s is nil.
func stringOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ToolContent is one block of a tool call's result content, per MCP's
// tools/call result shape. Only the "text" content type is produced by
// this server today.
type ToolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ToolCallResult is the "result" payload of a tools/call response. IsError
// signals a tool-level failure (e.g. the daemon was unreachable) — per the
// MCP spec, tool execution errors are reported this way, inside a normal
// JSON-RPC result, rather than as a JSON-RPC-level error: a JSON-RPC error
// means the *call itself* was malformed (unknown method, bad params), not
// that the tool ran and failed.
type ToolCallResult struct {
	Content []ToolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func textResult(format string, args ...any) ToolCallResult {
	return ToolCallResult{Content: []ToolContent{{Type: "text", Text: fmt.Sprintf(format, args...)}}}
}

func errorResult(format string, args ...any) ToolCallResult {
	return ToolCallResult{Content: []ToolContent{{Type: "text", Text: fmt.Sprintf(format, args...)}}, IsError: true}
}

// toolDef is the "tools/list" entry for one tool: its name, a short
// human-readable description, and a JSON Schema describing its input.
type toolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// toolHandler executes one tools/call invocation. args is the raw
// "arguments" object from the request (may be nil/empty).
type toolHandler func(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult

// registeredTool pairs a tool's listing metadata with its handler.
type registeredTool struct {
	def     toolDef
	handler toolHandler
}

// The twelve MCP tools. mom's design guidance warns against growing this
// surface ("Avoid an oversized MCP surface.") for tools that add new
// capability — mom_feedback and mom_candidates remain out of scope for
// that reason. Two sets of tools here are deliberate exceptions,
// and both are exceptions of the same narrow kind: they complete a
// capability mom already ships half of, rather than adding a new one.
//
//   - mom_invalidate/mom_update/mom_delete expose a correction and removal
//     path over data mom_remember/mom_supersede already create, needed
//     because mom otherwise has no way for an agent to fix or retract a
//     mistaken memory.
//   - mom_workstream_set was listed alongside mom_feedback as out of scope
//     when this comment was written, on the reading that it was new
//     capability. It is not: the workstreams table, Store.FindActiveByBranch,
//     BuildHandoff, mom_handoff and the handoff section of the session-open
//     block all shipped, and none of them had a writer. Store.Create and
//     Store.Update were called from nowhere in production code, so the
//     table stayed empty — 0 rows across 48 real sessions — and mom_handoff
//     always answered "no active workstream". The concern being guarded
//     against is surface that earns nothing; this is the one call that
//     makes an entire shipped feature start working.
//
// mom_search, mom_get (mom-5w5.2), mom_remember (mom-5w5.3),
// mom_history/mom_supersede (mom-5w5.4), mom_handoff (mom-5w5.5), and
// mom_workstream_set, and mom_invalidate/mom_update/mom_delete all have real handlers below
// (handleSearch/handleGet/handleRemember/handleHistory/handleSupersede/
// handleHandoff/handleInvalidate/handleUpdate/handleDelete) backed by the
// daemon's "search"/"get"/"remember"/"history"/"supersede"/"handoff"/
// "invalidate"/"update"/"delete" actions.
func (s *Server) registerTools() {
	registerHandler := func(name, description string, schema json.RawMessage, handler toolHandler) {
		s.tools[name] = registeredTool{
			def:     toolDef{Name: name, Description: description, InputSchema: schema},
			handler: handler,
		}
		s.toolOrder = append(s.toolOrder, name)
	}

	registerHandler("mom_search",
		"Search what this project already knows: past decisions, constraints, conventions, and approaches already tried and rejected. Call this before planning non-trivial work or changing code whose history you do not know, so an earlier decision gets reused instead of rediscovered or silently contradicted. Results are project-isolated: only this project's memories (plus organization-wide and global ones) come back, never another project's, even a sibling repository in the same organization. To read another project, pass its key as project (that project only); to search every project, pass project \"*\". Also reaches candidate and superseded memories, which automatic context never shows.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"query": {"type": "string", "description": "free-text search query"},
				"project": {"type": "string", "description": "optional project scope, as a full key like \"github.com/org/repo\" or a bare repo name (a bare name that fits two projects is refused, with the candidates listed). Defaults to the project detected from the MCP server process's own cwd (or dir), which is not necessarily yours -- mom_projects lists the valid keys. Results are isolated to that one project; naming another project reads that project only. Pass \"*\" to search all projects -- the only way to read across them."},
				"dir": {"type": "string", "description": "optional: run as if this MCP server were invoked from this directory instead of its own process cwd -- lets a caller in a different repo than the server's launch directory get correct project detection"},
				"type": {"type": "string", "enum": ["decision", "constraint", "learning", "anti-pattern", "convention", "rejected-approach", "workstream-state"], "description": "optional filter to one kind of memory"},
				"status": {"type": "string", "enum": ["all", "candidate", "superseded", "latest"], "description": "optional status breadth filter: \"latest\" (default) matches automatic retrieval (verified/active only); \"all\" reaches every lifecycle status; \"candidate\"/\"superseded\" reach only that one status"},
				"limit": {"type": "integer", "description": "maximum number of results to return for this call; overrides the server's default result cap (usually 5) up to an absolute ceiling of 50. Omit to use the default cap."}
			},
			"required": ["query"]
		}`),
		handleSearch)

	registerHandler("mom_knows",
		"Browse what this project remembers, newest first, without a search query. Call this to survey what is on record -- including candidates awaiting review, which search and automatic context leave out by default. Browsing is project-scoped: only this project's memories are listed (pass project to browse another one). Pass only page_token to continue a page sequence.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"project": {"type": "string", "description": "optional project scope; browses that one project only (\"*\" is not accepted -- use mom_search to look across projects). Defaults to the project detected from the MCP server process's own working directory, which is not necessarily the repository you are working in -- mom_projects lists the valid keys."},
				"dir": {"type": "string", "description": "optional: run as if this MCP server were invoked from this directory instead of its own process cwd -- lets a caller in a different repo than the server's launch directory get correct project detection"},
				"status": {"type": "string", "enum": ["all", "candidate", "verified", "active", "superseded", "deprecated", "invalidated", "disputed"], "default": "all", "description": "optional lifecycle status filter; defaults to all"},
				"limit": {"type": "integer", "minimum": 1, "default": 5, "description": "maximum rows per page; defaults to 5"},
				"page_token": {"type": "string", "description": "opaque continuation token; cannot be combined with project, status, or limit"}
			}
		}`),
		handleKnows)

	registerHandler("mom_get",
		"Read one memory in full, including its body and the evidence behind it. Call this after a search or an automatic context entry when the one-line summary is not enough to act on -- typically to see the reasoning, or to check what the claim was actually based on before relying on it.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"memory_id": {"type": "string", "description": "id of the memory to retrieve"}
			},
			"required": ["memory_id"]
		}`),
		handleGet)

	registerHandler("mom_remember",
		"Record something worth knowing next session: a decision and why it was made, a constraint that must hold, a convention to follow, an approach that was tried and rejected, or a hard-won lesson. Call this as soon as such a thing is settled, while the reasoning is still at hand. Record only what could not be reconstructed by reading the repository -- the why behind a choice, not what the code already says. Scope defaults to the current project. For the live, current state of in-flight work, use mom_workstream_set instead, which mom_handoff actually reads.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"type": {"type": "string", "enum": ["decision", "constraint", "learning", "anti-pattern", "convention", "rejected-approach"], "description": "what kind of knowledge this is: \"decision\" (a choice made, with its reasoning), \"constraint\" (something that must hold), \"learning\" (a hard-won discovery), \"anti-pattern\" (something that keeps going wrong), \"convention\" (how this project does things), \"rejected-approach\" (tried and deliberately not taken)"},
				"title": {"type": "string", "description": "short title"},
				"summary": {"type": "string", "description": "one-line summary"},
				"body": {"type": "string", "description": "optional full body text"},
				"project_id": {"type": "string", "description": "project this belongs to, as a full key like \"github.com/org/repo\". Omit only when the memory really is project-independent or you know the server shares your working directory: the fallback is the project detected from the MCP server process's own cwd, which is not necessarily the repository you are working in. The result says which project it resolved to -- check it."},
				"dir": {"type": "string", "description": "optional: run as if this MCP server were invoked from this directory instead of its own process cwd -- lets a caller in a different repo than the server's launch directory get correct project detection"},
				"organization": {"type": "string", "description": "optional organization scope"},
				"component": {"type": "string", "description": "optional component scope"},
				"workstream_id": {"type": "string", "description": "optional workstream scope"},
				"evidence": {"type": "array", "items": {"type": "string"}, "description": "optional evidence references"},
				"status": {"type": "string", "enum": ["candidate", "verified"], "description": "defaults to \"verified\", since calling this tool is itself a deliberate decision to record something. Pass \"candidate\" for a tentative memory that should be reviewed before it starts influencing future sessions -- candidates are excluded from automatic context."}
			},
			"required": ["type", "title", "summary"]
		}`),
		handleRemember)

	registerHandler("mom_history",
		"Trace how a memory reached its current form, oldest to newest. Call this when a memory looks stale or contradicts what you are seeing, to find out what it replaced and why the position changed.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"memory_id": {"type": "string", "description": "id of any memory in the chain to inspect"}
			},
			"required": ["memory_id"]
		}`),
		handleHistory)

	registerHandler("mom_supersede",
		"Replace a memory that has been overtaken by a newer decision, in one atomic step that records the link between them. Call this instead of mom_remember whenever the new knowledge supersedes something already recorded -- it keeps the chain intact, so the reasoning behind the change stays traceable rather than leaving two memories that disagree.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"old_id": {"type": "string", "description": "id of the currently active memory being superseded"},
				"type": {"type": "string", "enum": ["decision", "constraint", "learning", "anti-pattern", "convention", "rejected-approach"], "description": "kind of knowledge the replacement records; same vocabulary as mom_remember's type"},
				"title": {"type": "string", "description": "short title"},
				"summary": {"type": "string", "description": "one-line summary"},
				"body": {"type": "string", "description": "optional full body text"},
				"project_id": {"type": "string", "description": "project this belongs to, as a full key like \"github.com/org/repo\". Omit only when the memory really is project-independent or you know the server shares your working directory: the fallback is the project detected from the MCP server process's own cwd, which is not necessarily the repository you are working in. The result says which project it resolved to -- check it."},
				"organization": {"type": "string", "description": "optional organization scope"},
				"component": {"type": "string", "description": "optional component scope"},
				"workstream_id": {"type": "string", "description": "optional workstream scope"},
				"evidence": {"type": "array", "items": {"type": "string"}, "description": "optional evidence references"},
				"status": {"type": "string", "enum": ["candidate", "verified"], "description": "optional status for the replacement; omit to make it the new authoritative head of the chain"}
			},
			"required": ["old_id", "type", "title", "summary"]
		}`),
		handleSupersede)

	registerHandler("mom_invalidate",
		"Mark a memory as wrong -- not merely outdated, but mistaken about something. Call this when you establish that a recorded claim was never true or no longer holds and nothing replaces it. The memory and its evidence are kept, just excluded from retrieval. If newer knowledge takes its place, use mom_supersede instead so the chain is preserved.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"memory_id": {"type": "string", "description": "id of the memory to invalidate"},
				"reason": {"type": "string", "description": "optional explanation, recorded as evidence on the memory before it is invalidated"}
			},
			"required": ["memory_id"]
		}`),
		handleInvalidate)

	registerHandler("mom_update",
		"Fix how an existing memory is written without changing what it means: a confusing summary, a typo, a missing detail in the body. Its status, scope, and supersession chain are untouched. If the meaning itself has changed, use mom_supersede; if it turned out to be wrong, use mom_invalidate. At least one field besides memory_id is required.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"memory_id": {"type": "string", "description": "id of the memory to correct"},
				"title": {"type": "string", "description": "corrected title"},
				"summary": {"type": "string", "description": "corrected one-line summary"},
				"body": {"type": "string", "description": "corrected full body text"},
				"importance": {"type": "string", "enum": ["low", "medium", "high", "critical"], "description": "corrected importance"},
				"confidence": {"type": "string", "description": "corrected free-text confidence label"},
				"component": {"type": "string", "description": "corrected component scope"},
				"workstream_id": {"type": "string", "description": "corrected workstream scope"}
			},
			"required": ["memory_id"]
		}`),
		handleUpdate)

	registerHandler("mom_delete",
		"Permanently erase a memory that should never have been recorded -- a test artifact, garbage, something recorded by accident. Irreversible. Knowledge that used to be true is not garbage: retire it with mom_invalidate or mom_supersede, both of which keep the record.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"memory_id": {"type": "string", "description": "id of the memory to permanently delete"},
				"confirm": {"type": "boolean", "description": "must be true -- deletion is permanent and cannot be undone"}
			},
			"required": ["memory_id", "confirm"]
		}`),
		handleDelete)

	registerHandler("mom_handoff",
		"Pick up where a previous session or another agent left off: the current goal, what is already done, the decisions that shaped it, and what remains. Call this when starting work on a project or branch whose recent history you were not part of. Read-only -- output matches `mom handoff` for the same state.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"project": {"type": "string", "description": "optional; one project only (\"*\" is not accepted). Defaults to the project detected from cwd (mom_projects lists valid keys)"},
				"branch": {"type": "string", "description": "git branch whose active workstream to summarize; omit for a project-only minimal handoff (no active workstream)"},
				"dir": {"type": "string", "description": "optional: run as if this MCP server were invoked from this directory instead of its own process cwd -- lets a caller in a different repo than the server's launch directory get correct project detection"}
			}
		}`),
		handleHandoff)

	registerHandler("mom_workstream_set",
		"Record where the work on this project and branch currently stands: the goal, what state it is in, what happens next, what is blocked. Call this when you finish a meaningful step, when you are about to run out of context, or when you stop mid-task -- this is what mom_handoff reads, so a later session picks up from what you write here instead of re-deriving it. Only the fields you pass are changed; the rest are left as they were. Set status to \"completed\" or \"abandoned\" when the work is done, so the branch stops offering a stale handoff. This is the one live, mutable pointer mom_handoff reads -- not the same as recording a memory via mom_remember.",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"goal": {"type": "string", "description": "what this stretch of work is trying to achieve"},
				"current_state": {"type": "string", "description": "where it stands right now -- what is done and working"},
				"next_action": {"type": "string", "description": "the concrete next step someone picking this up should take"},
				"blockers": {"type": "string", "description": "what is preventing progress, if anything; pass an empty string to clear a blocker that is resolved"},
				"status": {"type": "string", "enum": ["active", "completed", "abandoned"], "description": "lifecycle: defaults to \"active\" for a new workstream; set \"completed\" or \"abandoned\" to stop it being handed off"},
				"project_id": {"type": "string", "description": "optional project scope; defaults to the project detected from the MCP server process's own cwd"},
				"branch": {"type": "string", "description": "optional git branch; defaults to the branch detected from the MCP server process's own cwd"},
				"dir": {"type": "string", "description": "optional: run as if this MCP server were invoked from this directory instead of its own process cwd -- lets a caller in a different repo than the server's launch directory get correct project detection"}
			}
		}`),
		handleWorkstreamSet)

	registerHandler("mom_projects",
		"List every project mom holds memory for, most recently active first. Call this to find the exact project key to pass to mom_search or mom_handoff when you need a project other than the current directory's own.",
		json.RawMessage(`{
			"type": "object",
			"properties": {}
		}`),
		handleProjects)
}

// searchArgs is the decoded "arguments" object of a mom_search tools/call
// (see its inputSchema in registerTools above).
type searchArgs struct {
	Query   string  `json:"query"`
	Project *string `json:"project"`
	Dir     *string `json:"dir"`
	Type    *string `json:"type"`
	Status  *string `json:"status"`
	Limit   *int    `json:"limit"`
}

// handleSearch implements mom_search (MOM_IMPLEMENTATION_PLAN_v2.md §25.1):
// an explicit, deeper search than automatic context, forwarded to the
// daemon's "search" action with req.Search's filters applied on top of the
// free-text query. See registerTools' doc comment on where this diverges
// from `mom search` (cmd/mom/search.go)'s own scope.
func handleSearch(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in searchArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_search: invalid arguments: %v", err)
		}
	}
	if strings.TrimSpace(in.Query) == "" {
		return errorResult("mom_search: %q is required", "query")
	}

	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionSearch,
		Agent:   "mcp",
		CWD:     resolveCWD(stringOrEmpty(in.Dir)),
		Prompt:  in.Query,
		Search: &daemon.SearchRequest{
			ProjectID: in.Project,
			Type:      in.Type,
			Status:    in.Status,
			Limit:     in.Limit,
		},
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_search: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_search: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if len(resp.Results) == 0 {
		if resp.BroaderMatches > 0 {
			return textResult(
				"mom_search: no matches under default filters; %d candidate/superseded memory(ies) match -- try status: \"all\"",
				resp.BroaderMatches)
		}
		if len(resp.SuggestedProjects) > 0 {
			return textResult(
				"mom_search: no matches found; %q does not match any known project -- did you mean %s?",
				*in.Project, strings.Join(resp.SuggestedProjects, ", "))
		}
		if resp.Project == project.AllProjects {
			return textResult("mom_search: no matches found across all projects")
		}
		if resp.Project != "" {
			return textResult("mom_search: no matches found in project %s", resp.Project)
		}
		return textResult("mom_search: no matches found (no project detected — searched global scope only)")
	}

	// A header line per result in `mom search`'s scannable
	// "<id>  <score>  <status>  <title>" style (cmd/mom/search.go), with
	// the summary indented beneath it. Status is always shown so an
	// "all"/"candidate"/"superseded" result is never mistaken for
	// active/verified.
	//
	// The summary is here because the alternative was worse: a title and a
	// score do not tell a caller which hit is the one they want, so
	// choosing between results meant a mom_get per row — and an agent
	// facing that cost mostly just does not search. One extra line per row
	// makes a single call enough to act on, which is the difference
	// between a tool that gets used and one that does not.
	var b strings.Builder
	for _, r := range resp.Results {
		fmt.Fprintf(&b, "%s  %.2f  %-10s  %s\n", r.ID, r.Score, r.Status, r.Title)
		if summary := strings.TrimSpace(r.Summary); summary != "" {
			fmt.Fprintf(&b, "    %s\n", summary)
		}
	}
	return textResult("%s", strings.TrimRight(b.String(), "\n"))
}

// knowsArgs is the decoded "arguments" object of a mom_knows tools/call.
// Pointers preserve whether first-page fields were explicitly supplied.
type knowsArgs struct {
	Project   *string `json:"project"`
	Dir       *string `json:"dir"`
	Status    *string `json:"status"`
	Limit     *int    `json:"limit"`
	PageToken string  `json:"page_token"`
}

// handleKnows implements paginated memory browsing through the daemon so
// MCP and future socket clients share exactly one paging protocol.
func handleKnows(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in knowsArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_knows: invalid arguments: %v", err)
		}
	}

	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionKnows,
		Agent:   "mcp",
		CWD:     resolveCWD(stringOrEmpty(in.Dir)),
		Knows: &daemon.KnowsRequest{
			ProjectID: in.Project,
			Status:    in.Status,
			Limit:     in.Limit,
			PageToken: in.PageToken,
		},
	}
	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_knows: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_knows: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if len(resp.Knowledge) == 0 {
		if len(resp.SuggestedProjects) > 0 {
			return textResult(
				"mom_knows: no memories found; %q does not match any known project -- did you mean %s?",
				*in.Project, strings.Join(resp.SuggestedProjects, ", "))
		}
		return textResult("mom_knows: no memories found")
	}

	var b strings.Builder
	for _, item := range resp.Knowledge {
		fmt.Fprintf(&b, "%s  %s  [%s]\n", item.ID, item.Title, item.Status)
	}
	if resp.NextPage != "" {
		fmt.Fprintf(&b, "next_page: %s\n", resp.NextPage)
	}
	if resp.PreviousPage != "" {
		fmt.Fprintf(&b, "previous_page: %s\n", resp.PreviousPage)
	}
	return textResult("%s", strings.TrimRight(b.String(), "\n"))
}

// getArgs is the decoded "arguments" object of a mom_get tools/call.
type getArgs struct {
	MemoryID string `json:"memory_id"`
}

// handleGet implements mom_get (MOM_IMPLEMENTATION_PLAN_v2.md §25.2, §15
// Progressive Retrieval): fetch one complete memory by id from the daemon's
// "get" action and render everything automatic context/mom_search
// withhold — full body, confidence/importance, and evidence.
func handleGet(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in getArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_get: invalid arguments: %v", err)
		}
	}
	if strings.TrimSpace(in.MemoryID) == "" {
		return errorResult("mom_get: %q is required", "memory_id")
	}

	req := daemon.Request{
		Version:  daemon.CurrentVersion,
		Action:   daemon.ActionGet,
		Agent:    "mcp",
		MemoryID: in.MemoryID,
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_get: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_get: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if resp.Memory == nil {
		return errorResult("mom_get: daemon returned no memory detail for %q", in.MemoryID)
	}

	return textResult("%s", formatMemoryDetail(resp.Memory))
}

// formatMemoryDetail renders a daemon.MemoryDetail as a readable text
// block: id/type/status/title/summary always shown, optional fields only
// when present, and the body last and always labeled — the one field
// automatic retrieval's render.go never includes.
func formatMemoryDetail(m *daemon.MemoryDetail) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ID: %s\n", m.ID)
	fmt.Fprintf(&b, "Type: %s\n", m.Type)
	fmt.Fprintf(&b, "Status: %s\n", m.Status)
	fmt.Fprintf(&b, "Title: %s\n", m.Title)
	fmt.Fprintf(&b, "Summary: %s\n", m.Summary)
	if m.Confidence != "" {
		fmt.Fprintf(&b, "Confidence: %s\n", m.Confidence)
	}
	if m.Importance != "" {
		fmt.Fprintf(&b, "Importance: %s\n", m.Importance)
	}
	if len(m.Tags) > 0 {
		fmt.Fprintf(&b, "Tags: %s\n", strings.Join(m.Tags, ", "))
	}
	if len(m.Evidence) > 0 {
		b.WriteString("Evidence:\n")
		for _, e := range m.Evidence {
			fmt.Fprintf(&b, "- %s\n", e)
		}
	}
	b.WriteString("\nBody:\n")
	if m.Body != "" {
		b.WriteString(m.Body)
	} else {
		b.WriteString("(none)")
	}
	return b.String()
}

// historyArgs is the decoded "arguments" object of a mom_history
// tools/call.
type historyArgs struct {
	MemoryID string `json:"memory_id"`
}

// handleHistory implements mom_history (MOM_IMPLEMENTATION_PLAN_v2.md
// §25.4, §10 Supersession Model): resolve the full supersession chain
// containing memory_id — any link in the chain may be passed — and render
// it oldest-to-newest.
func handleHistory(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in historyArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_history: invalid arguments: %v", err)
		}
	}
	if strings.TrimSpace(in.MemoryID) == "" {
		return errorResult("mom_history: %q is required", "memory_id")
	}

	req := daemon.Request{
		Version:  daemon.CurrentVersion,
		Action:   daemon.ActionHistory,
		Agent:    "mcp",
		MemoryID: in.MemoryID,
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_history: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_history: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if len(resp.History) == 0 {
		return errorResult("mom_history: daemon returned an empty chain for %q", in.MemoryID)
	}

	return textResult("%s", formatHistoryChain(resp.History))
}

// formatHistoryChain renders a daemon.Response.History chain (oldest to
// newest) as a summary line — "D001 -> D018 -> D041" — followed by each
// link's full detail block (formatMemoryDetail), in the same order,
// separated by blank lines.
func formatHistoryChain(chain []daemon.MemoryDetail) string {
	ids := make([]string, 0, len(chain))
	for _, m := range chain {
		ids = append(ids, m.ID)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Chain: %s\n", strings.Join(ids, " -> "))
	for _, m := range chain {
		m := m
		b.WriteString("\n")
		b.WriteString(formatMemoryDetail(&m))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// Status values mom_remember accepts as an explicit override, mirroring
// internal/memory.StatusCandidate/StatusVerified without importing that
// package here — the MCP layer talks to the daemon purely in wire terms
// (plain strings), the same way searchArgs.Type/Status above pass their
// filters through as bare strings rather than internal/memory types.
const (
	rememberStatusCandidate = "candidate"
	rememberStatusVerified  = "verified"
)

// rememberArgs is the decoded "arguments" object of a mom_remember
// tools/call (see its inputSchema in registerTools above). Scope fields
// are flat top-level properties (project_id/organization/component/
// workstream_id) rather than a nested "scope" object, matching
// daemon.RememberRequest's own JSON shape and searchArgs' precedent of
// exposing filters as flat properties.
type rememberArgs struct {
	Type         string   `json:"type"`
	Title        string   `json:"title"`
	Summary      string   `json:"summary"`
	Body         string   `json:"body"`
	ProjectID    string   `json:"project_id"`
	Dir          string   `json:"dir"`
	Organization string   `json:"organization"`
	Component    string   `json:"component"`
	WorkstreamID string   `json:"workstream_id"`
	Evidence     []string `json:"evidence"`
	Status       string   `json:"status"`
}

// handleRemember implements mom_remember (MOM_IMPLEMENTATION_PLAN_v2.md
// §25.3): create a candidate or verified memory. type/title/summary are
// validated before any daemon call is attempted, since a missing required
// field is a caller-input problem, not a daemon-availability one (unlike
// the daemon-unreachable case below, which is reported as a tool error
// rather than surfaced as a caller mistake).
//
// status is optional and defaults to "candidate" — the lifecycle's own
// conservative default (§9) — unless the caller explicitly passes
// "verified", the highest-confidence "explicit agent decision" promotion
// path alongside explicit user instruction (§21.2). Any other explicit
// status value is rejected up front the same way a missing required field
// is, rather than silently coerced or forwarded to the daemon.
func handleRemember(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in rememberArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_remember: invalid arguments: %v", err)
		}
	}
	if strings.TrimSpace(in.Type) == "" {
		return errorResult("mom_remember: %q is required", "type")
	}
	if strings.TrimSpace(in.Title) == "" {
		return errorResult("mom_remember: %q is required", "title")
	}
	if strings.TrimSpace(in.Summary) == "" {
		return errorResult("mom_remember: %q is required", "summary")
	}

	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status != "" && status != rememberStatusCandidate && status != rememberStatusVerified {
		return errorResult("mom_remember: status must be %q or %q if specified, got %q", rememberStatusCandidate, rememberStatusVerified, in.Status)
	}
	if status == "" {
		// An omitted status defaults to verified here, unlike the daemon's
		// own default of candidate (dispatchRemember), because of who the
		// caller is: reaching this handler means an agent deliberately
		// called mom_remember, which is the "explicit agent decision"
		// promotion path rather than something inferred from a turn's
		// events.
		//
		// The distinction is not cosmetic. Only verified and active are
		// AutomaticRetrievalEligible, so a candidate scores 0 and is hard-
		// excluded from automatic context — a memory the agent chose to
		// record would be written, acknowledged, and then never surfaced
		// again unless somebody reviewed it by hand. Live usage showed
		// what that costs: 29 candidates accumulated against 0 promotions
		// across 47 sessions, so in practice the review step does not
		// happen and defaulting to it means defaulting to invisible.
		//
		// Candidate remains available by asking for it explicitly, which
		// is the right call for a genuinely tentative memory, and
		// extraction-born drafts still default to candidate on the daemon
		// side where no agent vouched for them.
		status = rememberStatusVerified
	}

	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionRemember,
		Agent:   "mcp",
		CWD:     resolveCWD(in.Dir),
		Remember: &daemon.RememberRequest{
			Type:         in.Type,
			Title:        in.Title,
			Summary:      in.Summary,
			Body:         in.Body,
			ProjectID:    in.ProjectID,
			Organization: in.Organization,
			Component:    in.Component,
			WorkstreamID: in.WorkstreamID,
			Evidence:     in.Evidence,
			Status:       status,
		},
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_remember: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_remember: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if resp.MemoryID == "" {
		return errorResult("mom_remember: daemon returned no memory id")
	}

	reportedStatus := status
	if reportedStatus == "" {
		reportedStatus = rememberStatusCandidate
	}
	// Naming the resolved project is the whole mitigation for MCP having
	// no way to learn the caller's working directory: when project_id is
	// omitted, scope comes from wherever this server process was started,
	// and saying so is what lets a caller notice a memory landing in the
	// wrong repository.
	if resp.Project != "" {
		return textResult("Remembered as %s (status: %s, project: %s)", resp.MemoryID, reportedStatus, resp.Project)
	}
	return textResult("Remembered as %s (status: %s, project: none — global scope)", resp.MemoryID, reportedStatus)
}

// supersedeArgs is the decoded "arguments" object of a mom_supersede
// tools/call (see its inputSchema in registerTools above). old_id
// identifies the currently active memory being replaced; the remaining
// fields describe the replacement memory, mirroring rememberArgs exactly
// (flat scope properties, same status vocabulary) since creating that
// replacement takes the same inputs a fresh mom_remember call does.
type supersedeArgs struct {
	OldID        string   `json:"old_id"`
	Type         string   `json:"type"`
	Title        string   `json:"title"`
	Summary      string   `json:"summary"`
	Body         string   `json:"body"`
	ProjectID    string   `json:"project_id"`
	Organization string   `json:"organization"`
	Component    string   `json:"component"`
	WorkstreamID string   `json:"workstream_id"`
	Evidence     []string `json:"evidence"`
	Status       string   `json:"status"`
}

// handleSupersede implements mom_supersede (MOM_IMPLEMENTATION_PLAN_v2.md
// §25.5, §10 Supersession Model): create a replacement memory and mark
// old_id superseded, atomically, via the daemon's "supersede" action.
// old_id/type/title/summary are validated before any daemon call is
// attempted, mirroring handleRemember's validate-before-dispatch style
// exactly — a missing required field is a caller-input problem, not a
// daemon-availability one.
func handleSupersede(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in supersedeArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_supersede: invalid arguments: %v", err)
		}
	}
	if strings.TrimSpace(in.OldID) == "" {
		return errorResult("mom_supersede: %q is required", "old_id")
	}
	if strings.TrimSpace(in.Type) == "" {
		return errorResult("mom_supersede: %q is required", "type")
	}
	if strings.TrimSpace(in.Title) == "" {
		return errorResult("mom_supersede: %q is required", "title")
	}
	if strings.TrimSpace(in.Summary) == "" {
		return errorResult("mom_supersede: %q is required", "summary")
	}

	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status != "" && status != rememberStatusCandidate && status != rememberStatusVerified {
		return errorResult("mom_supersede: status must be %q or %q if specified, got %q", rememberStatusCandidate, rememberStatusVerified, in.Status)
	}

	req := daemon.Request{
		Version:  daemon.CurrentVersion,
		Action:   daemon.ActionSupersede,
		Agent:    "mcp",
		MemoryID: in.OldID,
		Remember: &daemon.RememberRequest{
			Type:         in.Type,
			Title:        in.Title,
			Summary:      in.Summary,
			Body:         in.Body,
			ProjectID:    in.ProjectID,
			Organization: in.Organization,
			Component:    in.Component,
			WorkstreamID: in.WorkstreamID,
			Evidence:     in.Evidence,
			Status:       status,
		},
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_supersede: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_supersede: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if resp.MemoryID == "" {
		return errorResult("mom_supersede: daemon returned no memory id for the replacement")
	}

	return textResult("Superseded %s with %s", in.OldID, resp.MemoryID)
}

// invalidateArgs is the decoded "arguments" object of a mom_invalidate
// tools/call (see its inputSchema in registerTools above).
type invalidateArgs struct {
	MemoryID string `json:"memory_id"`
	Reason   string `json:"reason"`
}

// handleInvalidate implements mom_invalidate (MOM_IMPLEMENTATION_PLAN_v2.md
// §9 Memory Lifecycle, §53): mark a memory wrong (not merely out of date --
// that's mom_supersede's job) via the daemon's "invalidate" action, which
// records an optional reason as evidence before transitioning the memory to
// invalidated.
func handleInvalidate(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in invalidateArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_invalidate: invalid arguments: %v", err)
		}
	}
	if strings.TrimSpace(in.MemoryID) == "" {
		return errorResult("mom_invalidate: %q is required", "memory_id")
	}

	req := daemon.Request{
		Version:  daemon.CurrentVersion,
		Action:   daemon.ActionInvalidate,
		Agent:    "mcp",
		MemoryID: in.MemoryID,
		Invalidate: &daemon.InvalidateRequest{
			Reason: in.Reason,
		},
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_invalidate: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_invalidate: %s: %s", resp.Error.Code, resp.Error.Message)
	}

	return textResult("Invalidated %s", in.MemoryID)
}

// updateArgs is the decoded "arguments" object of a mom_update tools/call
// (see its inputSchema in registerTools above). Pointer fields distinguish
// "not supplied" (leave unchanged) from a supplied empty string (clear the
// field), matching daemon.UpdateRequest's own shape exactly.
type updateArgs struct {
	MemoryID     string  `json:"memory_id"`
	Title        *string `json:"title"`
	Summary      *string `json:"summary"`
	Body         *string `json:"body"`
	Importance   *string `json:"importance"`
	Confidence   *string `json:"confidence"`
	Component    *string `json:"component"`
	WorkstreamID *string `json:"workstream_id"`
}

// handleUpdate implements mom_update (MOM_IMPLEMENTATION_PLAN_v2.md §9):
// correct the content of an existing memory in place via the daemon's
// "update" action, without touching its lifecycle status, scope, or
// supersession chain.
func handleUpdate(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in updateArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_update: invalid arguments: %v", err)
		}
	}
	if strings.TrimSpace(in.MemoryID) == "" {
		return errorResult("mom_update: %q is required", "memory_id")
	}
	if in.Title == nil && in.Summary == nil && in.Body == nil && in.Importance == nil &&
		in.Confidence == nil && in.Component == nil && in.WorkstreamID == nil {
		return errorResult("mom_update: at least one field to change is required (title, summary, body, importance, confidence, component, or workstream_id)")
	}

	req := daemon.Request{
		Version:  daemon.CurrentVersion,
		Action:   daemon.ActionUpdate,
		Agent:    "mcp",
		MemoryID: in.MemoryID,
		Update: &daemon.UpdateRequest{
			Title:        in.Title,
			Summary:      in.Summary,
			Body:         in.Body,
			Importance:   in.Importance,
			Confidence:   in.Confidence,
			Component:    in.Component,
			WorkstreamID: in.WorkstreamID,
		},
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_update: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_update: %s: %s", resp.Error.Code, resp.Error.Message)
	}

	return textResult("Updated %s", in.MemoryID)
}

// deleteArgs is the decoded "arguments" object of a mom_delete tools/call
// (see its inputSchema in registerTools above).
type deleteArgs struct {
	MemoryID string `json:"memory_id"`
	Confirm  bool   `json:"confirm"`
}

// handleDelete implements mom_delete (MOM_IMPLEMENTATION_PLAN_v2.md §9):
// permanently remove a memory via the daemon's "delete" action --
// internal/memory.Store.Delete's escape hatch outside mom's normal
// never-hard-delete lifecycle, for a memory that should never have existed
// at all. confirm must be explicitly true; anything else is rejected before
// any daemon call is attempted, the same validate-before-dispatch style
// every other handler in this file uses.
func handleDelete(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in deleteArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_delete: invalid arguments: %v", err)
		}
	}
	if strings.TrimSpace(in.MemoryID) == "" {
		return errorResult("mom_delete: %q is required", "memory_id")
	}
	if !in.Confirm {
		return errorResult("mom_delete: %q must be true -- deletion of %q is permanent and cannot be undone", "confirm", in.MemoryID)
	}

	req := daemon.Request{
		Version:  daemon.CurrentVersion,
		Action:   daemon.ActionDelete,
		Agent:    "mcp",
		MemoryID: in.MemoryID,
		Delete: &daemon.DeleteRequest{
			Confirm: true,
		},
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_delete: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_delete: %s: %s", resp.Error.Code, resp.Error.Message)
	}

	return textResult("Deleted %s", in.MemoryID)
}

// handoffArgs is the decoded "arguments" object of a mom_handoff
// tools/call (see its inputSchema in registerTools above).
type handoffArgs struct {
	Project string  `json:"project"`
	Branch  string  `json:"branch"`
	Dir     *string `json:"dir"`
}

// handleHandoff implements mom_handoff (MOM_IMPLEMENTATION_PLAN_v2.md §25,
// §55, §58): the structured handoff view for project (and, if given,
// branch's active workstream), forwarded to the daemon's "handoff" action,
// which renders it via the exact same internal/workstream.BuildHandoff/
// Format `mom handoff` (cmd/mom/handoff.go) uses — so this tool's output is
// identical to the CLI's for identical stored state. project is optional,
// like mom_remember's project_id: when omitted, the daemon falls back to
// the project detected from req.CWD (see resolveCWD below).
func handleHandoff(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in handoffArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_handoff: invalid arguments: %v", err)
		}
	}

	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionHandoff,
		Agent:   "mcp",
		CWD:     resolveCWD(stringOrEmpty(in.Dir)),
		Handoff: &daemon.HandoffRequest{
			ProjectID: in.Project,
			Branch:    in.Branch,
		},
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_handoff: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_handoff: %s: %s", resp.Error.Code, resp.Error.Message)
	}

	return textResult("%s", resp.Handoff)
}

// handleProjects implements mom_projects: every distinct project mom holds
// memory for, forwarded to the daemon's "projects" action (internal/memory.
// Store.ListProjects). Takes no arguments.
func handleProjects(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionProjects,
		Agent:   "mcp",
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_projects: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_projects: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if len(resp.Projects) == 0 {
		return textResult("mom_projects: no projects seen yet")
	}

	var b strings.Builder
	for _, p := range resp.Projects {
		fmt.Fprintf(&b, "%s", p.ProjectID)
		if p.Organization != "" {
			fmt.Fprintf(&b, "  (%s)", p.Organization)
		}
		fmt.Fprintf(&b, "  %d memories, last activity %s\n", p.MemoryCount, p.LastActivity)
	}
	return textResult("%s", b.String())
}

// toolDefs returns the registered tools' listing metadata, in the fixed
// order they were registered.
func (s *Server) toolDefs() []toolDef {
	defs := make([]toolDef, 0, len(s.toolOrder))
	for _, name := range s.toolOrder {
		defs = append(defs, s.tools[name].def)
	}
	return defs
}

// workstreamSetArgs is the decoded "arguments" object of a
// mom_workstream_set tools/call. The content fields are pointers so an
// omitted field (leave as-is) stays distinguishable from an empty one
// (clear it) all the way to the daemon.
type workstreamSetArgs struct {
	Goal         *string `json:"goal"`
	CurrentState *string `json:"current_state"`
	NextAction   *string `json:"next_action"`
	Blockers     *string `json:"blockers"`
	Status       string  `json:"status"`
	ProjectID    string  `json:"project_id"`
	Branch       string  `json:"branch"`
	Dir          string  `json:"dir"`
}

// handleWorkstreamSet records the current state of work for a project and
// branch, which is what gives mom_handoff something to return.
func handleWorkstreamSet(ctx context.Context, s *Server, args json.RawMessage) ToolCallResult {
	var in workstreamSetArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return errorResult("mom_workstream_set: invalid arguments: %v", err)
		}
	}
	if in.Goal == nil && in.CurrentState == nil && in.NextAction == nil &&
		in.Blockers == nil && strings.TrimSpace(in.Status) == "" {
		return errorResult("mom_workstream_set: pass at least one of goal, current_state, next_action, blockers, status")
	}

	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionWorkstreamSet,
		Agent:   "mcp",
		CWD:     resolveCWD(in.Dir),
		WorkstreamSet: &daemon.WorkstreamRequest{
			ProjectID:    in.ProjectID,
			Branch:       in.Branch,
			Goal:         in.Goal,
			CurrentState: in.CurrentState,
			NextAction:   in.NextAction,
			Blockers:     in.Blockers,
			Status:       in.Status,
		},
	}

	resp, ok := daemon.TryContext(ctx, s.socketPath, req, s.daemonTimeout)
	if !ok {
		return errorResult("mom_workstream_set: mom daemon unreachable at %s (is `mom daemon` running?)", s.socketPath)
	}
	if resp.Error != nil {
		return errorResult("mom_workstream_set: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	msg := fmt.Sprintf("Workstream %s updated for project %s", resp.Workstream, resp.Project)
	if resp.GoalCarriedForward {
		msg += " (goal carried forward from prior completed workstream)"
	}
	return textResult("%s", msg)
}
