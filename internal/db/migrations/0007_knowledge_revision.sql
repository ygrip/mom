-- 0007_knowledge_revision.sql: the global knowledge revision counter
-- (MOM_IMPLEMENTATION_PLAN_v2.md §52 Shared Knowledge Revisions, bd task
-- mom-7gy.5).
--
-- §52 requires a single, monotonically increasing counter that bumps on
-- every verified-knowledge write and that a retrieval can read as a stable
-- snapshot value without needing custom MVCC — SQLite's own transaction
-- isolation already gives read consistency within one query/transaction, so
-- this migration's only job is to give that counter a durable, atomically
-- updatable home.
--
-- A single-row table (rather than e.g. a MAX(id) over a log table) is the
-- simplest possible design that is still fully durable and atomic: the
-- current value is read with `SELECT revision FROM knowledge_revision WHERE
-- id = 1` and advanced with `UPDATE knowledge_revision SET revision =
-- revision + 1 WHERE id = 1`, both single-statement, single-row operations
-- that SQLite (and this migration's `id = 1` CHECK) guarantee can never
-- target more than the one row. Wrapping that UPDATE inside the same
-- transaction as the verified-knowledge write it accompanies (done in
-- internal/memory, not here) is what makes the counter and the write it
-- describes atomic together.
CREATE TABLE IF NOT EXISTS knowledge_revision (
    -- Enforces exactly one row: any INSERT with id != 1 fails the CHECK, and
    -- the PRIMARY KEY prevents a second id = 1 row.
    id       INTEGER PRIMARY KEY CHECK (id = 1),
    revision INTEGER NOT NULL DEFAULT 0
);

-- Seed the single row if it is not already present. INSERT OR IGNORE makes
-- this migration safe to reason about even if the row somehow already
-- existed (it never will on a fresh apply, since the table is also created
-- above, but this keeps the seeding step itself idempotent and independent
-- of the CREATE TABLE succeeding via IF NOT EXISTS on a pre-existing table).
INSERT OR IGNORE INTO knowledge_revision (id, revision) VALUES (1, 0);
