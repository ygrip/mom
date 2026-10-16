-- 0017_path_projects.sql: persistent project identities for non-Git paths.
--
-- A non-Git directory has no repository history or remote URL. Mom records
-- its canonical absolute path in its own database and assigns a random id.
-- The directory is never modified. A moved path becomes a separate scope.
CREATE TABLE IF NOT EXISTS path_projects (
    id             TEXT PRIMARY KEY NOT NULL,
    canonical_path TEXT NOT NULL UNIQUE,
    created_at     TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
