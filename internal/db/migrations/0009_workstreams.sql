-- 0009_workstreams.sql: workstream state (bd task mom-7gy.8).
--
-- Per MOM_IMPLEMENTATION_PLAN_v2.md §22 (Workstream State) and §54
-- (Workstreams as Shared Cross-Session State): mom provides centralized
-- session continuity WITHOUT writing an ACTIVE.md (or any other file) into
-- the repository being worked on. A workstream is a central mom entity,
-- looked up by (project_id, branch) rather than by any repo-local file, so
-- multiple sessions/agents (e.g. a Claude Code session and a Codex session)
-- working on the same goal on the same branch can share one workstream's
-- state.
--
-- project_id is a plain nullable-free TEXT column (not a foreign key),
-- matching the existing convention in 0002_memories.sql of not
-- foreign-keying against `projects` from other in-flight schema work.
--
-- branch is nullable: a workstream is typically branch-scoped (per §22's
-- lookup-by-branch model), but is not required to be, so lookups/inserts
-- that don't yet know a branch are not blocked by a NOT NULL constraint.
CREATE TABLE IF NOT EXISTS workstreams (
    id            TEXT PRIMARY KEY NOT NULL,
    project_id    TEXT NOT NULL,
    branch        TEXT,
    goal          TEXT,
    current_state TEXT,
    next_action   TEXT,
    blockers      TEXT,
    -- status is a TEXT enum: "active" (in progress), "completed" (goal
    -- reached), or "abandoned" (given up on / superseded). Branch-aware
    -- lookup (FindActiveByBranch) filters on status = 'active'.
    status        TEXT NOT NULL CHECK (status IN (
                      'active',
                      'completed',
                      'abandoned'
                  )),
    updated_at    TIMESTAMP NOT NULL
);

-- Branch-aware lookup: find the workstream(s) for a given (project, branch)
-- pair, per §22's "branch-aware lookup finds the active workstream".
CREATE INDEX IF NOT EXISTS idx_workstreams_project_branch
    ON workstreams (project_id, branch);

-- Find active (or any-status) workstreams within a project, e.g. listing
-- what's in flight for a project regardless of branch.
CREATE INDEX IF NOT EXISTS idx_workstreams_project_status
    ON workstreams (project_id, status);
