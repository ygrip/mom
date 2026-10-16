-- 0008_recovery_import.sql: tracking table for the recovery journal
-- import mechanism (MOM_IMPLEMENTATION_PLAN_v2.md §18, bd task mom-7gy.7).
--
-- Hooks that cannot reach the daemon write minimal events to
-- ~/.local/share/mom/recovery/*.jsonl (see internal/recovery.WriteEvent).
-- When the daemon starts, it imports those files exactly once
-- (internal/recovery.Import). There is no `events` table yet (that lands
-- with mom-1ck.3's event journal), so this migration adds the minimal
-- durable record needed to satisfy "mark/import once": one row per
-- recovery file that has already been imported, keyed by filename so a
-- re-run of Import can recognize and skip it.
CREATE TABLE imported_recovery_files (
    filename TEXT PRIMARY KEY,
    imported_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
