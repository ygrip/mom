-- 0011_project_config.sql: per-project config overrides (bd task mom-6cz.6),
-- per MOM_IMPLEMENTATION_PLAN_v2.md §41: "Project-specific configuration
-- should remain in mom's central DB rather than project files" (e.g.
-- `mom project set github.com/ygrip/testara context.max_memories 2`).
--
-- project_key is a plain TEXT column (not a foreign key), matching the
-- existing convention elsewhere in this schema (see 0009_workstreams.sql)
-- of not foreign-keying against `projects` from other in-flight schema
-- work: overrides can be set for a project mom has not seen activity from
-- yet, and `projects` rows are upserted independently.
--
-- config_key/config_value are both plain TEXT: config_key is a dotted path
-- matching internal/config.Config's TOML keys (e.g. "context.max_memories"),
-- and config_value is that field's value in its string form, validated and
-- type-converted by internal/config.ApplyOverride at read/write time rather
-- than by a SQL CHECK constraint here, matching this schema's convention of
-- enforcing such rules in Go (see 0005_projects_sessions.sql's session
-- status column comment).
CREATE TABLE IF NOT EXISTS project_config (
    project_key  TEXT NOT NULL,
    config_key   TEXT NOT NULL,
    config_value TEXT NOT NULL,
    updated_at   TIMESTAMP NOT NULL,
    PRIMARY KEY (project_key, config_key)
);
