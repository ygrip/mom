-- 0015_memories_browse_indexes.sql: support newest-first keyset browsing
-- for all-status and lifecycle-filtered memory listing.
CREATE INDEX IF NOT EXISTS idx_memories_browse_project_updated_id
    ON memories (project_id, updated_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_memories_browse_project_status_updated_id
    ON memories (project_id, status, updated_at DESC, id DESC);
