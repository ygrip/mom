-- 0004_local_projects.sql: local (remote-less) project identity mapping
-- (bd task mom-bbw.2), per MOM_IMPLEMENTATION_PLAN_v2.md §6.1.
--
-- For a git repository with no configured "origin" remote, there is no
-- stable URL to derive a project key from (internal/project.ProjectKey).
-- Instead mom generates a persistent local id and keys it off a
-- git_fingerprint (the repo's root commit hash — see
-- internal/project.GitFingerprint) so the SAME repository resolves to the
-- same id even after the checkout is renamed or moved, and so that
-- `git worktree add` checkouts (which share the same underlying object
-- database, and therefore the same root commit) resolve to their parent
-- repository's id rather than minting a new one.
--
-- This table lives ONLY in the central Mom database (this file, embedded
-- into the mom binary) — nothing is ever written into the repository being
-- identified, so a remote-less repo stays completely untouched.
CREATE TABLE IF NOT EXISTS local_projects (
    -- Generated id (crypto/rand-based random hex string — see
    -- internal/project.newLocalProjectID), not derived from repo content,
    -- since the whole point is a stable identity that survives moves.
    id                TEXT PRIMARY KEY NOT NULL,
    -- Most recently observed git root path for this project. Updated (not
    -- replaced by a new row) whenever the same git_fingerprint is resolved
    -- from a different path, i.e. the checkout was renamed or moved.
    current_root_path TEXT NOT NULL,
    -- Stable fingerprint identifying the repository itself, independent of
    -- its path: the repo's root commit hash (see GitFingerprint). Unique
    -- because each distinct remote-less repository must map to exactly one
    -- local project id.
    git_fingerprint   TEXT NOT NULL UNIQUE,
    created_at        TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_local_projects_git_fingerprint
    ON local_projects (git_fingerprint);
