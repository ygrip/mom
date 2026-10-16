// Package metrics implements mom's minimal local diagnostic counters
// (MOM_IMPLEMENTATION_PLAN_v2.md §32, bd task mom-6cz.4): a small
// upsertable counter/gauge table, deliberately not a metrics subsystem.
// `mom status` reads these to report retrieval latency, result counts,
// and similar locally-tracked numbers with no external service involved.
package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Bump increments the named counter's count by delta, creating the row on
// first use. sum_value is left untouched.
func Bump(ctx context.Context, db *sql.DB, name string, delta int64) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO metrics (name, count, sum_value, updated_at)
		VALUES (?, ?, 0, ?)
		ON CONFLICT(name) DO UPDATE SET
			count = count + excluded.count,
			updated_at = excluded.updated_at
	`, name, delta, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("metrics: bump %q: %w", name, err)
	}
	return nil
}

// Observe records one sample of value under name, incrementing count by 1
// and adding value to sum_value, creating the row on first use. Reading
// sum_value/count back out gives the mean of every observed sample.
func Observe(ctx context.Context, db *sql.DB, name string, value float64) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO metrics (name, count, sum_value, updated_at)
		VALUES (?, 1, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			count = count + 1,
			sum_value = sum_value + excluded.sum_value,
			updated_at = excluded.updated_at
	`, name, value, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("metrics: observe %q: %w", name, err)
	}
	return nil
}

// Metric is one named counter/gauge's current state.
type Metric struct {
	Count    int64
	SumValue float64
}

// Mean returns SumValue/Count, or 0 if Count is 0.
func (m Metric) Mean() float64 {
	if m.Count == 0 {
		return 0
	}
	return m.SumValue / float64(m.Count)
}

// Load reads every recorded metric, keyed by name. A name with no recorded
// observations is simply absent from the returned map.
func Load(ctx context.Context, db *sql.DB) (map[string]Metric, error) {
	rows, err := db.QueryContext(ctx, `SELECT name, count, sum_value FROM metrics`)
	if err != nil {
		return nil, fmt.Errorf("metrics: load: %w", err)
	}
	defer rows.Close()

	out := make(map[string]Metric)
	for rows.Next() {
		var name string
		var m Metric
		if err := rows.Scan(&name, &m.Count, &m.SumValue); err != nil {
			return nil, fmt.Errorf("metrics: load: scan: %w", err)
		}
		out[name] = m
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("metrics: load: %w", err)
	}
	return out, nil
}
