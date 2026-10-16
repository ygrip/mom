-- 0014_memories_fts_porter.sql: switch memories_fts's tokenizer to porter
-- stemming chained onto unicode61, so a query for "run" matches a memory
-- containing "running"/"runs"/"ran" and vice versa. FTS5 tokenizes MATCH
-- query text through the same tokenizer as indexed content, so this
-- benefits both indexing and querying with no change needed anywhere else
-- (internal/retrieval/search.go's sanitizeFTSQuery/Search).
--
-- FTS5 does not support altering a virtual table's tokenizer in place, and
-- memories_fts is a standalone (non-external-content) table holding its own
-- copy of every row's text, not a view over memories/memory_tags -- so the
-- table is dropped, recreated with the new tokenize clause, and
-- repopulated from live source data. This is safe: memories_fts is a
-- derived index, never a source of truth, and memories/memory_tags
-- themselves are never touched here.

DROP TRIGGER IF EXISTS trg_memories_fts_ai;
DROP TRIGGER IF EXISTS trg_memories_fts_au;
DROP TRIGGER IF EXISTS trg_memories_fts_ad;
DROP TRIGGER IF EXISTS trg_memory_tags_ai;
DROP TRIGGER IF EXISTS trg_memory_tags_ad;

DROP TABLE IF EXISTS memories_fts;

CREATE VIRTUAL TABLE memories_fts USING fts5 (
    id UNINDEXED,
    title,
    summary,
    body,
    tags,
    tokenize = 'porter unicode61'
);

-- Repopulate from live source data using the exact same GROUP_CONCAT(tag,
-- ' ') aggregation internal/db/fts.go's RebuildFTS and the triggers below
-- use, so this one-time repopulation and any later RebuildFTS call are
-- guaranteed to produce identical memories_fts contents.
INSERT INTO memories_fts (id, title, summary, body, tags)
SELECT
    m.id, m.title, m.summary, m.body,
    COALESCE((SELECT GROUP_CONCAT(tag, ' ') FROM memory_tags WHERE memory_id = m.id), '')
FROM memories m;

-- Triggers are unchanged from 0003_memories_fts.sql: their bodies never
-- reference the tokenizer, only the table's column structure, which is
-- identical to before.
CREATE TRIGGER IF NOT EXISTS trg_memories_fts_ai
AFTER INSERT ON memories
BEGIN
    INSERT INTO memories_fts (id, title, summary, body, tags)
    VALUES (
        new.id, new.title, new.summary, new.body,
        COALESCE((SELECT GROUP_CONCAT(tag, ' ') FROM memory_tags WHERE memory_id = new.id), '')
    );
END;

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

CREATE TRIGGER IF NOT EXISTS trg_memories_fts_ad
AFTER DELETE ON memories
BEGIN
    DELETE FROM memories_fts WHERE id = old.id;
END;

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
