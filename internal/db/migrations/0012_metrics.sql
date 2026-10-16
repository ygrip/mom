-- 0011_metrics.sql: minimal local diagnostic counters for `mom status`
-- (MOM_IMPLEMENTATION_PLAN_v2.md §32, bd task mom-6cz.4).
--
-- Mom stays "a diagnostic, not an observability platform": one small
-- upsertable counter/gauge table, not a metrics subsystem. `count` tracks
-- how many observations were recorded under `name`; `sum_value` is their
-- running total, so an average (e.g. mean retrieval latency) is
-- sum_value/count. A pure counter (e.g. zero_result_count) just bumps
-- `count` and leaves `sum_value` at 0.
CREATE TABLE metrics (
    name TEXT PRIMARY KEY,
    count INTEGER NOT NULL DEFAULT 0,
    sum_value REAL NOT NULL DEFAULT 0,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
