-- 0002_memories.sql: durable memory tables (mom-bbw.4).
--
-- Schema follows MOM_IMPLEMENTATION_PLAN_v2.md §11 (Durable Memory Schema)
-- and §12 (SQLite Schema) field-for-field. This migration only creates the
-- base relational tables — the FTS5 virtual table over title/summary/body/
-- tags is a separate later migration (mom-bbw.8).
--
-- id scheme: ids are caller-supplied, human-facing strings (e.g. "D041",
-- "C012" per §10/§11 examples) — decision/constraint/etc. prefix plus a
-- sequence number chosen by the caller. Uniqueness is enforced purely by the
-- TEXT PRIMARY KEY constraint below; no auto-generation or allocation logic
-- lives in this migration — that belongs to the CRUD layer (mom-bbw.5).
--
-- project_id / workstream_id are plain nullable TEXT columns, not foreign
-- keys, because the `projects` and `workstreams` tables from §12 are owned
-- by other in-flight work (internal/project) and are not created here.
--
-- confidence is a freeform caller-supplied TEXT label (§11 lists it as a
-- field distinct from `status`; the plan's own example uses the value
-- "verified" for confidence even though "verified" is also a status value,
-- so no CHECK enum is imposed here — status is the governed lifecycle
-- field, confidence is a free label such as "tentative" or "verified").
--
-- importance is a TEXT enum: low/medium/high/critical (§11 shows it as a
-- word like "high" in the example; "critical" is added above "high" as the
-- natural top of a four-step scale).
CREATE TABLE IF NOT EXISTS memories (
    -- SQLite's PRIMARY KEY on a non-INTEGER column does not imply NOT NULL
    -- (unlike an INTEGER PRIMARY KEY rowid alias), so NOT NULL is explicit
    -- here to actually prevent NULL ids.
    id              TEXT PRIMARY KEY NOT NULL,
    type            TEXT NOT NULL CHECK (type IN (
                        'decision',
                        'constraint',
                        'learning',
                        'anti-pattern',
                        'convention',
                        'rejected-approach',
                        'workstream-state'
                    )),
    status          TEXT NOT NULL CHECK (status IN (
                        'candidate',
                        'verified',
                        'active',
                        'superseded',
                        'deprecated',
                        'invalidated',
                        'disputed'
                    )),
    project_id      TEXT,
    organization    TEXT,
    component       TEXT,
    workstream_id   TEXT,
    title           TEXT NOT NULL,
    summary         TEXT NOT NULL,
    body            TEXT,
    confidence      TEXT,
    importance      TEXT CHECK (importance IS NULL OR importance IN (
                        'low',
                        'medium',
                        'high',
                        'critical'
                    )),
    supersedes_id   TEXT REFERENCES memories (id) ON DELETE SET NULL,
    created_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at    TIMESTAMP,
    successful_uses INTEGER NOT NULL DEFAULT 0,
    harmful_uses    INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_memories_project_status_type
    ON memories (project_id, status, type);

CREATE INDEX IF NOT EXISTS idx_memories_status
    ON memories (status);

-- memory_tags: free-form tags per memory (§11 `tags`), many-to-one.
CREATE TABLE IF NOT EXISTS memory_tags (
    memory_id TEXT NOT NULL REFERENCES memories (id) ON DELETE CASCADE,
    tag       TEXT NOT NULL,
    PRIMARY KEY (memory_id, tag)
);

-- memory_evidence: supporting evidence per memory (§11 `evidence`), e.g. a
-- test name or short description, many-to-one.
CREATE TABLE IF NOT EXISTS memory_evidence (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    memory_id  TEXT NOT NULL REFERENCES memories (id) ON DELETE CASCADE,
    evidence   TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_memory_evidence_memory_id
    ON memory_evidence (memory_id);

-- memory_relations: relations to other memories other than supersession,
-- which is already tracked via memories.supersedes_id per §11/§10 (e.g.
-- "related-to"). No business logic here, just the columns.
CREATE TABLE IF NOT EXISTS memory_relations (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    memory_id         TEXT NOT NULL REFERENCES memories (id) ON DELETE CASCADE,
    related_memory_id TEXT NOT NULL REFERENCES memories (id) ON DELETE CASCADE,
    relation_type     TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_memory_relations_memory_id
    ON memory_relations (memory_id);

CREATE INDEX IF NOT EXISTS idx_memory_relations_related_memory_id
    ON memory_relations (related_memory_id);
