// Package daemon defines the mom daemon: the long-running background
// process that owns SQLite access, retrieval/ranking, event journaling, and
// session/workstream state (MOM_IMPLEMENTATION_PLAN_v2.md §19).
//
// This file defines the wire protocol (§43 "API / Internal Protocol") that
// hook adapters and CLI clients speak to the daemon over its Unix domain
// socket. It is intentionally scoped to types, encoding, and validation
// only — there is no listener, socket, or dispatcher here. The socket
// server that accepts connections and routes requests to real handlers
// (internal/retrieval, internal/memory, ...) is a separate, later piece of
// work (mom-7gy.2) that imports these types.
//
// # Shape
//
// A client sends one JSON-encoded Request per call and reads back one
// JSON-encoded Response. Every request carries a protocol Version and an
// Action; the remaining fields are action-specific and most are omitted
// when irrelevant to the action being invoked (`omitempty` throughout), so
// a "context" request looks like:
//
//	{"version":1,"action":"context","agent":"claude","cwd":"/repo","session":"s1","prompt":"fix selenium grid"}
//
// and its response looks like:
//
//	{"context":"[MOM]\nD041 ...","memories":["D041"],"tokens":74}
//
// Unknown/extra fields present in an incoming JSON payload are ignored by
// Go's encoding/json when unmarshaling into a struct (there is no
// DisallowUnknownFields call anywhere in this package), which is what
// gives the protocol forward compatibility: an older daemon can decode a
// request sent by a newer client that has grown fields it doesn't know
// about yet, and vice versa.
//
// # Actions
//
// The known action set (§16 hook integration, §26 CLI, §52 revisions):
//
//   - "context"       — rank + render memory for a prompt (§43, §16.2 UserPromptSubmit)
//   - "event"         — journal a structured event (§8.1: edit/command/test/error/tool_failure/git)
//   - "session_start" — register an agent/session/project/branch (§16.1)
//   - "session_end"   — finalize a session (§16.5)
//   - "remember"      — create a durable memory (§8.2, `mom remember`)
//   - "search"        — ad hoc memory search (§26 `mom search`)
//   - "get"           — fetch one complete memory by id (§25.2 `mom_get`)
//   - "history"       — resolve a memory's full supersession chain (§25.4 `mom_history`, §10)
//   - "supersede"     — replace a memory and mark the old one superseded (§25.5 `mom_supersede`, §10)
//   - "invalidate"    — mark a memory wrong, not just out of date (§9, §53)
//   - "update"        — correct a memory's content in place, no lifecycle move (§9)
//   - "delete"        — permanently remove a memory; an escape hatch outside the normal never-hard-delete lifecycle (§9)
//   - "revision"      — report the daemon's current knowledge revision (§52)
//   - "handoff"       — structured cross-agent handoff summary (§25, §55, §58 `mom_handoff`)
//   - "projects"      — list every distinct project mom holds memory for (`mom_projects`)
//
// ValidateRequest is the intended single choke point for rejecting a
// request before it reaches per-action handling: the future dispatcher in
// mom-7gy.2 should call it first and, on error, write back the
// ProtocolError it produces (e.g. via NewErrorResponse) rather than
// attempting to route an invalid or unversioned request.
package daemon

import (
	"encoding/json"
	"fmt"
)

// CurrentVersion is the protocol version this build of mom speaks. It is
// sent as Request.Version by every client and checked by ValidateRequest.
const CurrentVersion = 1

// Action names recognized by ValidateRequest. Keep this list in sync with
// the doc comment above.
const (
	ActionContext      = "context"
	ActionEvent        = "event"
	ActionSessionStart = "session_start"
	ActionSessionEnd   = "session_end"
	ActionRemember     = "remember"
	ActionSearch       = "search"
	ActionGet          = "get"
	ActionHistory      = "history"
	ActionSupersede    = "supersede"
	ActionInvalidate   = "invalidate"
	ActionUpdate       = "update"
	ActionDelete       = "delete"
	ActionRevision     = "revision"
	ActionHandoff      = "handoff"
	ActionProjects     = "projects"
	ActionKnows        = "knows"
	// ActionWorkstreamSet records where the work on a project/branch
	// currently stands: goal, current state, next action, blockers. It is what makes "handoff" have anything to hand off.
	ActionWorkstreamSet = "workstream_set"
	// ActionSessionBlock returns the same [MOM] block "session_start"
	// does, without registering a session. It exists because
	// "session_start" INSERTs a sessions row and so cannot be called twice
	// for one session, while the block itself is useful more than once —
	// PreCompact wants it again just before the conversation is
	// summarized.
	ActionSessionBlock = "session_block"
)

// knownActions is the validation set for Request.Action.
var knownActions = map[string]bool{
	ActionContext:       true,
	ActionEvent:         true,
	ActionSessionStart:  true,
	ActionSessionEnd:    true,
	ActionRemember:      true,
	ActionSearch:        true,
	ActionGet:           true,
	ActionHistory:       true,
	ActionSupersede:     true,
	ActionInvalidate:    true,
	ActionUpdate:        true,
	ActionDelete:        true,
	ActionRevision:      true,
	ActionHandoff:       true,
	ActionProjects:      true,
	ActionKnows:         true,
	ActionWorkstreamSet: true,
	ActionSessionBlock:  true,
}

// Request is one call across the daemon socket. Version and Action are
// always set; every other field is action-specific and populated only for
// the actions that need it — callers omit fields irrelevant to their
// action, and `omitempty` keeps those absent from the encoded JSON.
type Request struct {
	Version int    `json:"version"`
	Action  string `json:"action"`

	// Common identity fields, used by most actions.
	Agent   string `json:"agent,omitempty"`
	CWD     string `json:"cwd,omitempty"`
	Session string `json:"session,omitempty"`

	// Prompt is the user prompt text for "context", and the free-text
	// query for "search".
	Prompt string `json:"prompt,omitempty"`

	// Branch identifies the current git branch. Used by "session_start"
	// and "session_end" (§16.1, §16.5); Agent/CWD/Session above are
	// reused for the same purpose rather than duplicated per-action.
	Branch string `json:"branch,omitempty"`

	// EventType/EventPayload carry an "event" request (§8.1). The payload
	// shape varies by event type (edit/command/test/error/tool_failure/
	// git) and is intentionally left as a raw, agent-neutral blob here —
	// interpreting it is internal/journal's job, not the wire protocol's.
	EventType    string          `json:"event_type,omitempty"`
	EventPayload json.RawMessage `json:"event_payload,omitempty"`

	// Remember carries the fields of a "remember" request (§8.2). A
	// "supersede" request (§25.5) also reuses this field for the
	// replacement memory's fields — creating that replacement takes
	// exactly the same Type/Title/Summary/Body/scope/Evidence/Status
	// inputs a fresh "remember" call does, so there is no separate payload
	// type for it.
	Remember *RememberRequest `json:"remember,omitempty"`

	// Search carries the optional filters of a "search" request, on top
	// of Prompt as the query text (§26).
	Search *SearchRequest `json:"search,omitempty"`

	// Knows carries the pagination state for a browse of project memories.
	Knows *KnowsRequest `json:"knows,omitempty"`

	// MemoryID identifies the memory a "get" or "history" request should
	// fetch/resolve (§25.2 `mom_get`, §25.4 `mom_history`), or the old
	// memory a "supersede" request (§25.5) should replace.
	MemoryID string `json:"memory_id,omitempty"`

	// Handoff carries the fields of a "handoff" request (§25, §55, §58
	// `mom_handoff`).
	Handoff *HandoffRequest `json:"handoff,omitempty"`

	// WorkstreamSet carries the payload of a "workstream_set" request.
	WorkstreamSet *WorkstreamRequest `json:"workstream_set,omitempty"`

	// Invalidate carries the optional payload of an "invalidate" action
	// (§9, §53): Request.MemoryID names the memory to invalidate.
	Invalidate *InvalidateRequest `json:"invalidate,omitempty"`

	// Update carries the payload of an "update" action: in-place content
	// corrections to the memory named by Request.MemoryID.
	Update *UpdateRequest `json:"update,omitempty"`

	// Delete carries the payload of a "delete" action: permanent removal
	// of the memory named by Request.MemoryID.
	Delete *DeleteRequest `json:"delete,omitempty"`
}

// RememberRequest is the payload of a "remember" action: the fields needed
// to create one durable memory (mirrors internal/memory.Memory's own
// creation fields).
type RememberRequest struct {
	Type    string `json:"type,omitempty"`
	Title   string `json:"title,omitempty"`
	Summary string `json:"summary,omitempty"`
	Body    string `json:"body,omitempty"`

	ProjectID    string `json:"project_id,omitempty"`
	Organization string `json:"organization,omitempty"`
	Component    string `json:"component,omitempty"`
	WorkstreamID string `json:"workstream_id,omitempty"`

	Evidence []string `json:"evidence,omitempty"`

	// Status optionally overrides the lifecycle status a freshly created
	// memory starts at (§9's default is "candidate"). It is left empty by
	// most callers, in which case dispatchRemember defaults it to
	// "candidate" exactly as before this field existed. A caller making a
	// deliberate, durable decision may set it to "verified" — the
	// "explicit agent decision" promotion path (§21.2) — bypassing the
	// conservative default. Any other value that fails memory.Status.Valid
	// is treated the same as empty (dispatchRemember falls back to
	// "candidate" rather than erroring), so this field is purely additive
	// and never a stricter validation surface than before.
	Status string `json:"status,omitempty"`
}

// SearchRequest is the payload of a "search" action: filters matching
// internal/retrieval.Query's shape. Pointer fields distinguish "not
// supplied" from a supplied zero value (an empty string / zero limit).
type SearchRequest struct {
	ProjectID    *string `json:"project_id,omitempty"`
	Organization *string `json:"organization,omitempty"`
	Component    *string `json:"component,omitempty"`
	WorkstreamID *string `json:"workstream_id,omitempty"`
	Type         *string `json:"type,omitempty"`

	// Status is one of retrieval.StatusFilter's values — "all",
	// "candidate", "superseded", or "latest" (mom-5w5.6, §25.1) — not a
	// raw internal/memory.Status value. Nil/empty means "latest": the
	// same verified/active-only, scope- and threshold-gated behavior
	// automatic retrieval uses, so an unset Status is a no-op for
	// existing callers. "all"/"candidate"/"superseded" deliberately reach
	// past automatic retrieval's hard status exclusion — that's the whole
	// point of an explicit search per §25.1/§3.3.
	Status *string `json:"status,omitempty"`

	// Limit, when set, overrides cfg.Context.MaxMemories for this "search"
	// request only — the final number of results returned, not just the SQL
	// candidate-fetch cap — clamped to at most retrieval.DefaultLimit
	// (dispatchSearch rejects a non-positive Limit as an invalid request
	// before clamping). Nil leaves cfg.Context.MaxMemories in effect,
	// unchanged. This field is read only by the "search" action; the
	// "context" action has no equivalent per-request override.
	Limit *int `json:"limit,omitempty"`
}

// KnowsRequest is the payload of a "knows" action. Pointer-valued first-page
// fields distinguish defaults from explicitly supplied values; PageToken
// continuations must omit all three first-page fields.
type KnowsRequest struct {
	ProjectID *string `json:"project_id,omitempty"`
	Status    *string `json:"status,omitempty"`
	Limit     *int    `json:"limit,omitempty"`
	PageToken string  `json:"page_token,omitempty"`
}

// HandoffRequest is the payload of a "handoff" action: the (project,
// branch) pair to build internal/workstream.BuildHandoff's structured view
// for. Like "context"/"remember", ProjectID is optional: an empty ProjectID
// falls back to the project detected from Request.CWD (dispatchHandoff
// calls detectScope, mirroring dispatchWorkstreamSet) — the MCP mom_handoff
// tool sends its own process cwd (or an explicit "dir" argument) as CWD, so
// callers usually need not name the project explicitly. Branch is optional:
// an empty Branch (or one with no active workstream) yields a minimal
// handoff naming just the project, exactly as internal/workstream.
// BuildHandoff already documents for "no active workstream" — not an error.
type HandoffRequest struct {
	ProjectID string `json:"project_id"`
	Branch    string `json:"branch,omitempty"`
}

// InvalidateRequest is the payload of an "invalidate" action: an optional
// reason recorded as evidence before the memory named by Request.MemoryID
// transitions to invalidated (§9, §53).
type InvalidateRequest struct {
	Reason string `json:"reason,omitempty"`
}

// UpdateRequest is the payload of an "update" action: an in-place content
// correction to the memory named by Request.MemoryID — title, summary,
// body, importance, confidence, component, and/or workstream_id. Every
// field is a pointer so "not supplied" (leave unchanged) is distinguishable
// from "supplied as empty" (clear the field); at least one must be
// non-nil. Unlike "remember"/"supersede", this never touches the memory's
// lifecycle status, scope (project/organization), type, or its tags/
// evidence/supersession chain — it is a correction of what the memory says,
// not a lifecycle move (use "invalidate"/"supersede" for that).
type UpdateRequest struct {
	Title        *string `json:"title,omitempty"`
	Summary      *string `json:"summary,omitempty"`
	Body         *string `json:"body,omitempty"`
	Importance   *string `json:"importance,omitempty"`
	Confidence   *string `json:"confidence,omitempty"`
	Component    *string `json:"component,omitempty"`
	WorkstreamID *string `json:"workstream_id,omitempty"`
}

// DeleteRequest is the payload of a "delete" action: permanent, irreversible
// removal of the memory named by Request.MemoryID (internal/memory.Store.
// Delete) — an escape hatch outside mom's normal never-hard-delete
// lifecycle (see Store.Delete's doc comment), for a memory that should
// never have existed at all. Confirm must be explicitly true or the action
// is rejected before any deletion is attempted; there is no default-true
// behavior for an irreversible action over this protocol.
type DeleteRequest struct {
	Confirm bool `json:"confirm"`
}

// Response is the reply to one Request. Only the fields relevant to the
// action that was called are populated; the rest are left at their zero
// value and omitted from the encoded JSON via `omitempty`.
type Response struct {
	// Context/Memories/Tokens answer a "context" request (§43): the
	// rendered [MOM] block, the ids of the memories it drew from, and the
	// block's rendered token count.
	Context  string   `json:"context,omitempty"`
	Memories []string `json:"memories,omitempty"`
	Tokens   int      `json:"tokens,omitempty"`

	// Revision answers a "revision" request (§52): the daemon's current
	// monotonically increasing knowledge revision.
	Revision int64 `json:"revision,omitempty"`

	// SessionID answers a "session_start" request. A
	// "session_start" response also carries Context: the session-open
	// [MOM] block, assembled structurally because there is no prompt yet
	// to rank against (see sessionopen.go).
	SessionID string `json:"session_id,omitempty"`

	// Nudge answers an "event" request that completed a capture-worthy
	// signal: a one-line prompt for the agent to record what it just
	// established, at most once per session (see capturenudge.go). Empty
	// on almost every event, which is the intended ratio.
	Nudge string `json:"nudge,omitempty"`

	// MemoryID answers a "remember" request: the id of the created
	// memory.
	MemoryID string `json:"memory_id,omitempty"`

	// Workstream answers a "workstream_set" request: the id of the
	// workstream that was created or updated.
	Workstream string `json:"workstream,omitempty"`

	// GoalCarriedForward answers a "workstream_set" request that started a
	// brand-new workstream (no active one existed for the project/branch)
	// without the caller supplying its own goal: true when the new
	// workstream's goal was defaulted from that branch's most recent
	// completed/abandoned workstream rather than left empty. False (the
	// default, hence omitempty) whenever the caller supplied a goal, an
	// existing active workstream was patched instead of a new one created,
	// or no prior workstream existed to carry a goal from.
	GoalCarriedForward bool `json:"goal_carried_forward,omitempty"`

	// Project reports the project scope a request actually resolved to,
	// for the actions where the caller may not have supplied one
	// ("remember", "search", "knows", "workstream_set", "handoff").
	//
	// It exists because that resolution is otherwise invisible and can be
	// wrong in a way nothing surfaces. MCP has no way to tell the server
	// where its caller is working, so an omitted scope falls back to the
	// project detected from the MCP server process's own working
	// directory — which is wherever the client happened to launch it, not
	// necessarily the repository the agent is in. A memory written under
	// the wrong project is not lost, but it is invisible from the place it
	// belongs to, and silently so. Reporting the resolved key lets a
	// caller notice.
	Project string `json:"project,omitempty"`

	// Results answers a "search" request (§26).
	Results []SearchResult `json:"results,omitempty"`

	// BroaderMatches answers a "search" request that found zero Results
	// under the default "latest" status filter: it is the count of
	// candidate/superseded memories (matching the same query and scope)
	// that a "status: all" search would have found, so a zero-result
	// response can hint at a broader search instead of looking like the
	// data simply isn't there (mom-jko). Zero (the default, hence
	// omitempty) when Results is non-empty, when statusFilter was already
	// something other than "latest", or when a "status: all" search would
	// also find nothing.
	BroaderMatches int `json:"broader_matches,omitempty"`

	// SuggestedProjects answers a "search" request whose explicit
	// Search.ProjectID matched no project mom actually holds memory for --
	// most likely a typo (internal/project.SuggestProjectKeys) -- with up
	// to 3 existing project keys that are close edit-distance matches,
	// most-similar first. Empty/omitted whenever ProjectID was unset,
	// already matched a real project, or nothing was close enough to
	// suggest.
	SuggestedProjects []string `json:"suggested_projects,omitempty"`

	// Memory answers a "get" request (§25.2): the complete memory,
	// including its body and evidence — the detail automatic
	// retrieval/render deliberately withholds (§15 Progressive Retrieval).
	// A "supersede" request (§25.5) also populates this with the newly
	// created replacement memory's full detail, on top of MemoryID above.
	Memory *MemoryDetail `json:"memory,omitempty"`

	// History answers a "history" request (§25.4, §10 Supersession Model):
	// every link of the supersession chain containing the requested
	// memory, oldest-to-newest — unlike Memory above, which only ever
	// carries one memory's detail.
	History []MemoryDetail `json:"history,omitempty"`

	// Handoff answers a "handoff" request (§25, §55, §58): the rendered
	// structured handoff summary text, identical to what `mom handoff`
	// prints for the same (project, branch) state — both surfaces call
	// internal/workstream.BuildHandoff/Format.
	Handoff string `json:"handoff,omitempty"`

	// Projects answers a "projects" request: every distinct project mom
	// holds memory for, most recently active first.
	Projects []ProjectInfo `json:"projects,omitempty"`

	// Knowledge and its cursor tokens answer a "knows" request.
	Knowledge    []KnowledgeResult `json:"knowledge,omitempty"`
	NextPage     string            `json:"next_page,omitempty"`
	PreviousPage string            `json:"previous_page,omitempty"`

	// Error is set instead of any of the above when the request could
	// not be handled. A response with no error simply omits this field
	// (nil *ProtocolError + `omitempty` marshals to no "error" key at
	// all, not `"error":null`).
	Error *ProtocolError `json:"error,omitempty"`
}

// ProjectInfo is one distinct project mom holds memory for, as answered by
// a "projects" request — the value an agent reads to discover what
// --project/"project" value to pass to "search"/"context" for a project
// other than the one its own cwd resolves to.
type ProjectInfo struct {
	ProjectID    string `json:"project_id"`
	Organization string `json:"organization,omitempty"`
	MemoryCount  int64  `json:"memory_count"`
	LastActivity string `json:"last_activity"`
}

// SearchResult is one row of a "search" response, mirroring §26's
// `mom search` output line (e.g. "D041  0.94  Remote driver selection").
type SearchResult struct {
	ID    string  `json:"id"`
	Score float64 `json:"score"`
	Title string  `json:"title"`

	// Status is the memory's internal/memory.Status value at search time.
	// It always carries the real status (not just when a non-"latest"
	// filter is used) so a result is never mistaken for active/verified
	// when it isn't — most relevant once SearchRequest.Status reaches past
	// "latest", but harmless and informative for "latest" too.
	Status string `json:"status"`

	// Summary is the memory's one-line summary. It is included so a
	// caller can judge relevance from the result list itself rather than
	// issuing a "get" per row: an ID, a score and a title are rarely
	// enough to tell which of several hits is the one worth opening, and
	// the cost of finding out was a round trip each. Body is deliberately
	// still withheld here — that remains "get"'s job under progressive
	// retrieval, and it is what would actually be expensive to return for
	// every row.
	Summary string `json:"summary,omitempty"`
}

// WorkstreamRequest is the payload of an ActionWorkstreamSet request.
//
// Every content field is a pointer so that "not supplied" is
// distinguishable from "supplied as empty". A caller updating only the
// next action must not silently erase the goal, and a caller deliberately
// clearing blockers must be able to say so — one nil, one pointer to "".
type WorkstreamRequest struct {
	// ProjectID and Branch identify which workstream this is. Both are
	// optional: the daemon resolves them from the request's CWD, which is
	// how a caller that simply is in the repository gets the right one.
	ProjectID string `json:"project_id,omitempty"`
	Branch    string `json:"branch,omitempty"`

	Goal         *string `json:"goal,omitempty"`
	CurrentState *string `json:"current_state,omitempty"`
	NextAction   *string `json:"next_action,omitempty"`
	Blockers     *string `json:"blockers,omitempty"`

	// Status moves the workstream through its lifecycle: "active"
	// (default for a new one), "completed", or "abandoned". Setting a
	// terminal status is how a branch stops offering a stale handoff to
	// the next session.
	Status string `json:"status,omitempty"`
}

// KnowledgeResult is one minimal memory listing row returned by "knows".
type KnowledgeResult struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

// MemoryDetail is one memory's complete detail, as answered by a "get"
// request (§25.2). It intentionally carries more than SearchResult (which
// only ever surfaces id/score/title): the whole point of `mom_get` is
// returning what automatic retrieval and `mom_search` withhold — the full
// body, confidence/importance, and evidence.
type MemoryDetail struct {
	ID         string   `json:"id"`
	Type       string   `json:"type"`
	Status     string   `json:"status"`
	Title      string   `json:"title"`
	Summary    string   `json:"summary"`
	Body       string   `json:"body,omitempty"`
	Confidence string   `json:"confidence,omitempty"`
	Importance string   `json:"importance,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Evidence   []string `json:"evidence,omitempty"`
}

// ProtocolError is a structured error carried in Response.Error, e.g. for
// an unrecognized action or a malformed request.
type ProtocolError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error implements the error interface so a ProtocolError can be returned
// directly from validation helpers.
func (e *ProtocolError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Well-known ProtocolError codes.
const (
	ErrCodeUnknownAction      = "unknown_action"
	ErrCodeInvalidRequest     = "invalid_request"
	ErrCodeUnsupportedVersion = "unsupported_version"
	ErrCodeNotFound           = "not_found"
)

// NewErrorResponse builds a Response whose only populated field is Error.
func NewErrorResponse(code, message string) Response {
	return Response{Error: &ProtocolError{Code: code, Message: message}}
}

// ValidateRequest checks that req is well-formed at the protocol level:
// its Version is one this build supports, and its Action is one of the
// known actions. It does not validate action-specific fields (e.g. that a
// "remember" request has a Type) — that belongs to whatever handles the
// action once dispatched.
//
// ValidateRequest itself returns a plain error (via *ProtocolError, which
// implements error) rather than a Response; the intended call site is the
// future daemon dispatcher (mom-7gy.2), which should call ValidateRequest
// first and, on a non-nil error, write back NewErrorResponse(code, msg)
// using the code embedded in the returned *ProtocolError instead of
// routing the request any further.
func ValidateRequest(req Request) error {
	if req.Version != CurrentVersion {
		return &ProtocolError{
			Code:    ErrCodeUnsupportedVersion,
			Message: fmt.Sprintf("unsupported protocol version %d (this build supports version %d)", req.Version, CurrentVersion),
		}
	}
	if !knownActions[req.Action] {
		return &ProtocolError{
			Code:    ErrCodeUnknownAction,
			Message: fmt.Sprintf("unknown action %q", req.Action),
		}
	}
	return nil
}
