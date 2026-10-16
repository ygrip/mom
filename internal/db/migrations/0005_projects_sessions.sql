-- 0005_projects_sessions.sql: general project registry and client session
-- tracking (bd task mom-bbw.3), per MOM_IMPLEMENTATION_PLAN_v2.md §12.
--
-- This is distinct from the `local_projects` table added in
-- 0004_local_projects.sql: `local_projects` is the no-remote-configured
-- identity fallback (git_fingerprint -> generated local id, per §6.1).
-- `projects` here is the general registry of every project mom has seen,
-- keyed by the canonical project_key (internal/project.ProjectKey / the
-- local_projects id for remote-less repos), and is populated "upsert on
-- sight" (see internal/project.ProjectStore.UpsertSeen).
CREATE TABLE IF NOT EXISTS projects (
    -- The project's id. We deliberately reuse the normalized project_key
    -- string itself as the primary key rather than minting a separate
    -- surrogate id: project_key is already a stable, unique identifier per
    -- §6 (or the local_projects id for remote-less repos), so a second
    -- generated id would be pure duplication with no benefit.
    id            TEXT PRIMARY KEY NOT NULL,
    -- Canonical project key (see internal/project.ProjectKey), e.g.
    -- "github.com/ygrip/testara". Always equal to id (see above); kept as
    -- its own UNIQUE NOT NULL column, rather than relying on callers to
    -- know id and project_key are the same thing, so callers can query by
    -- the semantically meaningful name.
    project_key   TEXT UNIQUE NOT NULL,
    -- Organization/owner segment of the project key (see
    -- internal/project.Organization), e.g. "ygrip". May be empty for
    -- projects without a clear owner segment (e.g. remote-less local
    -- projects).
    organization  TEXT,
    -- Git remote URL the project was last observed with, in its original
    -- (non-normalized) form, for display/debugging. May be empty for
    -- remote-less local projects.
    remote_url    TEXT,
    -- When this project was first seen by mom. Never updated after insert.
    first_seen_at TIMESTAMP NOT NULL,
    -- When this project was most recently seen by mom. Bumped on every
    -- UpsertSeen call.
    last_seen_at  TIMESTAMP NOT NULL
);

-- project_key already has an implicit index via its UNIQUE constraint;
-- this named index is added for clarity/consistency with the rest of the
-- schema (and to be explicit that lookups by project_key are expected to
-- be indexed, independent of the UNIQUE constraint's implementation).
CREATE INDEX IF NOT EXISTS idx_projects_project_key ON projects (project_key);

-- Client sessions (e.g. a single Claude Code / Codex CLI invocation),
-- per MOM_IMPLEMENTATION_PLAN_v2.md §12. This is intentionally the plain
-- flat schema from §12 only — the richer client.harness/model/
-- knowledge_revision/worktree/workstream session model in §51 is built on
-- top of this in a later task (mom-7gy.4).
CREATE TABLE IF NOT EXISTS sessions (
    -- Caller-supplied session id (e.g. the host agent's own session/
    -- conversation id), used as-is rather than generated here.
    id           TEXT PRIMARY KEY NOT NULL,
    -- Agent/harness name that owns this session, e.g. "claude", "codex".
    agent        TEXT NOT NULL,
    -- Project this session is working in. References projects(id); no
    -- FOREIGN KEY constraint is declared since project rows are upserted
    -- independently and out of order is not a concern mom needs SQLite to
    -- enforce here.
    project_id   TEXT,
    -- Git branch the session started on, if known. Nullable since not
    -- every session is tied to a git checkout.
    branch       TEXT,
    started_at   TIMESTAMP NOT NULL,
    -- Set when the session ends; NULL while the session is still active.
    ended_at     TIMESTAMP,
    -- One of "active" (session is ongoing) or "ended" (session has been
    -- explicitly closed via EndSession). No CHECK constraint is declared
    -- here, matching the rest of this schema's convention of enforcing
    -- enum validity in Go rather than in SQL.
    status       TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_sessions_project_id ON sessions (project_id);
