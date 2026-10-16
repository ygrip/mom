-- 0003_memories_fts.sql: FTS5 index over memory text (mom-bbw.8).
--
-- Schema follows MOM_IMPLEMENTATION_PLAN_v2.md §12 (SQLite Schema, "FTS
-- table" subsection): an FTS5 virtual table over title, summary, body, and
-- tags.
--
-- memories_fts is a standalone (non-external-content) FTS5 table, not an
-- `content=memories` external-content table: `tags` has no column of its
-- own on `memories` (memory_tags is a separate many-to-one table), so there
-- is no single source row to declare as external content. `id` is
-- UNINDEXED — it identifies the row for sync/lookup but is never matched
-- against by MATCH queries.
--
-- `tags` is a denormalized, space-joined string of a memory's tags
-- (`GROUP_CONCAT(tag, ' ')` over memory_tags), recomputed on every write
-- that could change it. Being a standalone table (not external-content),
-- plain DELETE/INSERT/UPDATE statements against memories_fts work fine —
-- the `INSERT INTO memories_fts(memories_fts) VALUES('delete')` special
-- syntax is only needed for external-content tables and is deliberately not
-- used here.
--
-- Sync is delete+reinsert per row rather than FTS5's UPDATE support, since
-- delete+reinsert is the simpler and equally safe standard pattern, and
-- every trigger below already needs to recompute the full row anyway.
CREATE VIRTUAL TABLE IF NOT EXISTS memories_fts USING fts5 (
    id UNINDEXED,
    title,
    summary,
    body,
    tags
);

-- New memory row -> new memories_fts row. Tags are recomputed from
-- memory_tags as of this instant, which will be empty if Create() (see
-- internal/memory/store.go) has not yet inserted this memory's tags in the
-- same transaction — the memory_tags triggers below re-sync the row once
-- tags land.
CREATE TRIGGER IF NOT EXISTS trg_memories_fts_ai
AFTER INSERT ON memories
BEGIN
    INSERT INTO memories_fts (id, title, summary, body, tags)
    VALUES (
        new.id, new.title, new.summary, new.body,
        COALESCE((SELECT GROUP_CONCAT(tag, ' ') FROM memory_tags WHERE memory_id = new.id), '')
    );
END;

-- Updated memory row -> delete+reinsert the memories_fts row with the new
-- title/summary/body (tags are recomputed too, though a plain Update() call
-- never changes them itself).
CREATE TRIGGER IF NOT EXISTS trg_memories_fts_au
AFTER UPDATE ON memories
BEGIN
    DELETE FROM memories_fts WHERE id = old.id;
    INSERT INTO memories_fts (id, title, summary, body, tags)
    VALUES (
        new.id, new.title, new.summary, new.body,
        COALESCE((SELECT GROUP_CONCAT(tag, ' ') FROM memory_tags WHERE memory_id = new.id), '')
    );
END;

-- Deleted memory row -> deleted memories_fts row.
CREATE TRIGGER IF NOT EXISTS trg_memories_fts_ad
AFTER DELETE ON memories
BEGIN
    DELETE FROM memories_fts WHERE id = old.id;
END;

-- A tag was added -> re-sync the affected memory's memories_fts row with a
-- freshly aggregated tags string. Selecting the memory row fresh from
-- `memories` (rather than trusting a cached title/summary/body) also means
-- this is a no-op if the memory itself no longer exists.
CREATE TRIGGER IF NOT EXISTS trg_memory_tags_ai
AFTER INSERT ON memory_tags
BEGIN
    DELETE FROM memories_fts WHERE id = new.memory_id;
    INSERT INTO memories_fts (id, title, summary, body, tags)
    SELECT
        m.id, m.title, m.summary, m.body,
        COALESCE((SELECT GROUP_CONCAT(tag, ' ') FROM memory_tags WHERE memory_id = m.id), '')
    FROM memories m WHERE m.id = new.memory_id;
END;

-- A tag was removed -> re-sync the affected memory's memories_fts row.
-- When this fires as part of a cascading delete of the parent memory row
-- (ON DELETE CASCADE from memory_tags to memories), the memory row is
-- already gone from `memories` by this point (foreign key actions run
-- before the parent row's own AFTER DELETE trigger), so the SELECT below
-- matches nothing and this is a harmless no-op — trg_memories_fts_ad
-- removes the memories_fts row afterwards.
CREATE TRIGGER IF NOT EXISTS trg_memory_tags_ad
AFTER DELETE ON memory_tags
BEGIN
    DELETE FROM memories_fts WHERE id = old.memory_id;
    INSERT INTO memories_fts (id, title, summary, body, tags)
    SELECT
        m.id, m.title, m.summary, m.body,
        COALESCE((SELECT GROUP_CONCAT(tag, ' ') FROM memory_tags WHERE memory_id = m.id), '')
    FROM memories m WHERE m.id = old.memory_id;
END;
