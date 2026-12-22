-- 0020_cheaper_fts_updates.sql: re-index a memory only when its indexed text
-- changes. The previous trigger fired on every column, so each status or usage
-- update scanned memories_fts (its id column is UNINDEXED) to rewrite an
-- unchanged row.

DROP TRIGGER IF EXISTS trg_memories_fts_au;

CREATE TRIGGER trg_memories_fts_au
AFTER UPDATE OF id, title, summary, body ON memories
BEGIN
    DELETE FROM memories_fts WHERE id = old.id;
    INSERT INTO memories_fts (id, title, summary, body, tags)
    VALUES (
        new.id, new.title, new.summary, new.body,
        COALESCE((SELECT GROUP_CONCAT(tag, ' ') FROM memory_tags WHERE memory_id = new.id), '')
    );
END;

-- Supersession history walks and the supersedes_id foreign key look memories
-- up by this column.
CREATE INDEX IF NOT EXISTS idx_memories_supersedes_id
    ON memories (supersedes_id) WHERE supersedes_id IS NOT NULL;
