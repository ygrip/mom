<!-- Managed by Mom. Re-run `mom skill install` to refresh. -->

# Workstreams: live state and handoff across sessions

A workstream is the one live, mutable pointer per project and branch that `mom_handoff` reads. It is not a memory: do not use `mom_remember` for in-flight status.

## Write

`mom_workstream_set {goal?, current_state?, next_action?, blockers?, status?, project_id?, branch?, dir?}`

- At least one of `goal`, `current_state`, `next_action`, `blockers`, `status` is required. Only the fields you pass change; the rest stay as they were.
- Call it at state changes: after a meaningful step, before you run out of context, and when you stop mid-task. Not after every edit.
- Write for a reader with no context: `current_state` is what is done and working; `next_action` is the single concrete next step; `goal` is what the stretch of work achieves.
- `blockers`: pass an empty string to clear a resolved blocker.
- `branch` and scope default to the MCP server's cwd, which may not be your repo: pass `dir` (absolute repo path) or `project_id` plus `branch`.

## Finish it

- Work done: `mom_workstream_set {status: "completed", dir}`. Work dropped: `status: "abandoned"`. Otherwise the branch keeps offering a stale handoff.
- Default status is `active` for a new workstream.

## Read (next session or another agent)

`mom_handoff {dir, branch}`

- Returns goal, what is done, the decisions that shaped it, and what remains. Read-only.
- Omit `branch` for a project-only summary with no active workstream.
- A project-only summary where you expected a workstream is not an error: nothing active was recorded for that branch (or it was marked completed/abandoned). Check the branch name once, then continue and start recording.

## With memories

- A decision made during the work goes to `mom_remember` (see the remember reference); the workstream only points at progress.
- On completion, `mom_workstream_set` with `completed` after the lasting decisions are recorded.
- Pass the same `branch` on write and read; a mismatch looks like an empty handoff.
