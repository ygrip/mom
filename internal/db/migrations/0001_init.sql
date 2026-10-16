-- 0001_init.sql: seed migration proving the migration pipeline end-to-end.
-- schema_meta is a tiny key/value table for schema-level bookkeeping (e.g.
-- feature flags introduced by later migrations); it is not the migration
-- tracking table itself — that is schema_migrations, managed by the
-- migration framework in migrate.go, not by any migration file.
CREATE TABLE IF NOT EXISTS schema_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
