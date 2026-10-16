-- 0010_events.sql: the raw event journal (bd task mom-1ck.3).
--
-- Per MOM_IMPLEMENTATION_PLAN_v2.md §8.1 (Event journal) and §45 Step 9:
-- while the daemon is up, every harness-neutral internal/events.Event is
-- written here as cheap structured evidence — NOT as a memory. Raw events
-- are never returned during normal memory retrieval (internal/retrieval
-- only ever queries `memories`/`memories_fts`, never this table); they
-- exist purely as evidence and as material for future learning/candidate
-- extraction (see mom-u2z.1).
--
-- This is the "daemon up" counterpart to internal/recovery's filesystem-
-- based recovery log, which instead covers the "daemon down" failure
-- scenario — the two are deliberately separate mechanisms, not merged.
--
-- project_id/session_id are plain nullable-free-of-FK TEXT columns,
-- matching the existing convention (see 0009_workstreams.sql) of not
-- foreign-keying against `projects`/session tables from other in-flight
-- schema work.
--
-- payload_json stores the event's full serialized Payload as a JSON text
-- blob (validated well-formed by internal/journal before insert, per the
-- "payloads are valid JSON" acceptance criterion) rather than being
-- decomposed into per-type columns, since Payload's shape varies by
-- EventType and a single opaque JSON column is what keeps this table
-- schema-stable as new event types/fields are added.
CREATE TABLE IF NOT EXISTS events (
    id           TEXT PRIMARY KEY NOT NULL,
    session_id   TEXT,
    project_id   TEXT,
    type         TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    created_at   TIMESTAMP NOT NULL
);

-- Evidence lookup by project, most-recent-first (ListByProject).
CREATE INDEX IF NOT EXISTS idx_events_project_created
    ON events (project_id, created_at);

-- Evidence lookup by session (ListBySession).
CREATE INDEX IF NOT EXISTS idx_events_session
    ON events (session_id);
