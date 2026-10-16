// workstreamset.go implements the "workstream_set" action: recording where
// the work on a project and branch currently stands.
//
// mom shipped the whole read side of workstream handoff — the workstreams
// table, Store.FindActiveByBranch, BuildHandoff, mom_handoff, and the
// handoff section of the session-open block — and no writer at all. Store.Create
// and Store.Update existed but were called from nowhere in production
// code, so the table stayed empty (0 rows across 48 sessions on the
// author's own install) and mom_handoff always answered "no active
// workstream". Every consumer worked correctly and had nothing to work on.
//
// The writer is deliberately agent-facing rather than inferred. A hook
// payload carries a session id, a cwd and a transcript path; it does not
// carry the goal of the work or what should happen next, and those cannot
// be derived from a list of edited files without guessing. The agent knows
// them, so the agent states them — the same reasoning that made explicit
// mom_remember the primary capture path rather than trigger-phrase
// extraction.
package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"mom/internal/project"
	"mom/internal/workstream"
)

// dispatchWorkstreamSet creates or updates the active workstream for a
// (project, branch) pair.
func dispatchWorkstreamSet(ctx context.Context, db *sql.DB, req Request) Response {
	in := req.WorkstreamSet
	if in == nil {
		return NewErrorResponse(ErrCodeInvalidRequest, `workstream_set requires a "workstream_set" payload`)
	}
	if in.Goal == nil && in.CurrentState == nil && in.NextAction == nil &&
		in.Blockers == nil && strings.TrimSpace(in.Status) == "" {
		return NewErrorResponse(ErrCodeInvalidRequest,
			"workstream_set requires at least one of goal, current_state, next_action, blockers, status")
	}

	status := strings.ToLower(strings.TrimSpace(in.Status))
	switch status {
	case "", workstream.StatusActive, workstream.StatusCompleted, workstream.StatusAbandoned:
	default:
		return NewErrorResponse(ErrCodeInvalidRequest,
			fmt.Sprintf("invalid workstream status %q: want active, completed, or abandoned", in.Status))
	}

	// A project the caller names is resolved onto the one stored key it can
	// mean, so a workstream is never written under a bare repo name or an
	// owner/repo spelling that no lookup by the real key would ever find
	// (the workstreams table holds exactly such rows: "punakawan",
	// "project-beta"). An ambiguous name is refused, not guessed.
	projectID := strings.TrimSpace(in.ProjectID)
	switch {
	case projectID == project.AllProjects:
		return NewErrorResponse(ErrCodeInvalidRequest,
			`workstream_set records one project's work; "*" (all projects) is only supported by search`)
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
		// Unlike a memory, a workstream has nowhere meaningful to live
		// without a project: FindActiveByBranch is the only way anything
		// reads one back, and it looks up by project.
		return NewErrorResponse(ErrCodeInvalidRequest,
			"workstream_set could not determine a project; pass project_id explicitly")
	}

	branch := strings.TrimSpace(in.Branch)
	if branch == "" {
		// Best-effort, and an empty branch is legitimate: the schema
		// allows it, and FindActiveByBranch matches it consistently, so a
		// detached HEAD or non-git directory gets one project-wide
		// workstream rather than an error.
		if detected, err := project.CurrentBranch(req.CWD); err == nil {
			branch = detected
		}
	}

	store := workstream.NewStore(db)
	existing, err := store.FindActiveByBranch(ctx, projectID, branch)
	switch {
	case err == nil:
		return updateWorkstream(ctx, store, existing, in, status, projectID)
	case errors.Is(err, workstream.ErrNotFound):
		return createWorkstream(ctx, store, in, status, projectID, branch, carriedGoal(ctx, store, in, projectID, branch))
	default:
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("workstream_set: %v", err))
	}
}

// carriedGoal returns the goal to default a brand-new workstream to when the
// caller did not supply one on this call. Completing or abandoning a
// workstream removes it from FindActiveByBranch, so the very next
// workstream_set call for that branch would otherwise start from a blank
// goal -- losing what was recorded unless the caller happens to restate it.
// It looks at the branch's most recently updated workstream (any status,
// via FindLatestByBranch) and reuses its goal only when that workstream
// reached a terminal status and actually had one; a plain ErrNotFound (no
// prior workstream at all) or an active one some other path already handled
// yields no default. Only the goal is ever carried forward -- current
// state, next action, and blockers describe finished work, not the new
// stretch, so those are left to in alone.
func carriedGoal(ctx context.Context, store *workstream.Store, in *WorkstreamRequest, projectID, branch string) *string {
	if in.Goal != nil {
		return nil
	}
	prior, err := store.FindLatestByBranch(ctx, projectID, branch)
	if err != nil {
		return nil
	}
	if prior.Status != workstream.StatusCompleted && prior.Status != workstream.StatusAbandoned {
		return nil
	}
	if !prior.Goal.Valid || prior.Goal.String == "" {
		return nil
	}
	return &prior.Goal.String
}

// updateWorkstream patches only the fields the caller supplied onto an
// existing active workstream. Field-level patching is the point: a caller
// that has just finished a step and wants to say so must not have to
// restate the goal, and restating it from memory is how a handoff drifts
// away from what was actually decided.
func updateWorkstream(ctx context.Context, store *workstream.Store, w *workstream.Workstream,
	in *WorkstreamRequest, status, projectID string) Response {

	applyField(&w.Goal, in.Goal)
	applyField(&w.CurrentState, in.CurrentState)
	applyField(&w.NextAction, in.NextAction)
	applyField(&w.Blockers, in.Blockers)
	if status != "" {
		w.Status = status
	}

	if err := store.Update(ctx, w); err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("workstream_set: %v", err))
	}
	return Response{Workstream: w.ID, Project: projectID}
}

// createWorkstream starts a new workstream. A status was not necessarily
// supplied — the common first call just states a goal — and a new
// workstream that is not active would be invisible the moment it was
// written, so it defaults to active.
//
// carriedGoal, when non-nil, is the goal to seed w with before in is applied
// -- see the carriedGoal helper above. It is applied first so an explicit
// in.Goal (handled by applyField below) always wins; carriedGoal is only
// ever non-nil when in.Goal is nil in the first place, but seeding before
// applyField keeps that guarantee true even if that changes later.
func createWorkstream(ctx context.Context, store *workstream.Store, in *WorkstreamRequest,
	status, projectID, branch string, carriedGoal *string) Response {

	if status == "" {
		status = workstream.StatusActive
	}
	w := &workstream.Workstream{
		ProjectID: projectID,
		Branch:    nullString(branch),
		Status:    status,
	}
	if carriedGoal != nil {
		w.Goal = nullString(*carriedGoal)
	}
	applyField(&w.Goal, in.Goal)
	applyField(&w.CurrentState, in.CurrentState)
	applyField(&w.NextAction, in.NextAction)
	applyField(&w.Blockers, in.Blockers)

	if err := store.Create(ctx, w); err != nil {
		return NewErrorResponse(ErrCodeInternal, fmt.Sprintf("workstream_set: %v", err))
	}
	return Response{Workstream: w.ID, Project: projectID, GoalCarriedForward: carriedGoal != nil}
}

// applyField writes src onto dst only when src was supplied. A pointer to
// the empty string is a supplied value and clears the field, which is how
// a caller says "there are no blockers any more".
func applyField(dst *sql.NullString, src *string) {
	if src == nil {
		return
	}
	*dst = nullString(*src)
}
