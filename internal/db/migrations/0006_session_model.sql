-- 0006_session_model.sql: extend the `sessions` table (created in
-- 0005_projects_sessions.sql) with the richer client session model from
-- MOM_IMPLEMENTATION_PLAN_v2.md §51 (bd task mom-7gy.4).
--
-- §51's session record carries client/harness metadata, a worktree path
-- distinct from project identity, a workstream reference, a knowledge
-- revision watermark, and a last_seen_at heartbeat separate from
-- started_at/ended_at. All new columns are nullable: per the mom-7gy.4
-- acceptance criteria, "no harness-specific field [is] required by the
-- core" -- a session that cannot report e.g. a model name must still be
-- able to register.
--
-- Uses ALTER TABLE ... ADD COLUMN, which SQLite supports without a table
-- rebuild as long as the added column has no NOT NULL-without-DEFAULT
-- constraint (all of these are nullable).

-- Harness/agent implementation that owns this session, e.g. "claude",
-- "codex". This is distinct from the pre-existing `agent` column (which is
-- NOT NULL and already serves as the primary agent identifier from §12);
-- `harness` is kept as separate, optional §51 client metadata so callers
-- are never forced to populate it just to register a session.
ALTER TABLE sessions ADD COLUMN harness TEXT;

-- Model identifier reported by the client (e.g. "claude-opus",
-- "gpt-5.6"), if the harness exposes one. Nullable: not every harness/
-- session context exposes a model name, and the core session model must
-- not depend on hidden per-model state (§51: "Mom must never depend on
-- proprietary hidden reasoning state from any specific model or
-- harness.").
ALTER TABLE sessions ADD COLUMN model TEXT;

-- Actual worktree path this session is operating in, distinct from
-- project_id: per §50's worktree independence guarantee, a single project
-- can have multiple concurrent worktrees (e.g. a git worktree add
-- checkout), so project_id alone does not identify which checkout a
-- session is using.
ALTER TABLE sessions ADD COLUMN worktree TEXT;

-- Workstream this session is associated with, if any. Deliberately not a
-- FOREIGN KEY: the workstreams table does not exist yet (mom-7gy.8) and
-- this column is only a plain, unconstrained reference for now.
ALTER TABLE sessions ADD COLUMN workstream_id TEXT;

-- Knowledge revision last seen/used by this session (§52's monotonically
-- increasing knowledge revision counter). This column only holds the
-- watermark; the mechanism that increments/publishes revisions is a
-- separate later task (mom-7gy.5).
ALTER TABLE sessions ADD COLUMN knowledge_revision INTEGER;

-- Last time this session was observed active (e.g. on each interaction),
-- distinct from started_at (set once) and ended_at (set on session end).
ALTER TABLE sessions ADD COLUMN last_seen_at TIMESTAMP;
