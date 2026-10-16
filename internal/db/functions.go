// functions.go registers mom's own SQL scalar functions against the
// "sqlite" driver, on top of modernc.org/sqlite's built-ins. Registration
// is process-wide (modernc.org/sqlite applies it to every connection opened
// after registration, not per-connection), so it happens once in an init()
// here rather than per Open call.
package db

import (
	"database/sql/driver"
	"fmt"

	sqlite "modernc.org/sqlite"

	"mom/internal/fuzzy"
)

func init() {
	// levenshtein(a, b) exposes internal/fuzzy.Levenshtein at the SQL
	// level for ranking existing project keys against a caller-typed value
	// that matched none of them -- the read-side complement to
	// internal/project.ValidateProjectID's write-side typo rejection.
	// Deterministic: the same two inputs always produce the same edit
	// distance.
	sqlite.MustRegisterDeterministicScalarFunction("levenshtein", 2, levenshteinSQL)
}

func levenshteinSQL(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
	a, err := sqlString(args[0])
	if err != nil {
		return nil, fmt.Errorf("levenshtein: argument 1: %w", err)
	}
	b, err := sqlString(args[1])
	if err != nil {
		return nil, fmt.Errorf("levenshtein: argument 2: %w", err)
	}
	return int64(fuzzy.Levenshtein(a, b)), nil
}

// sqlString coerces a SQL function argument to a string, treating SQL NULL
// as "" rather than erroring -- NULL project keys are never actually
// compared in practice, but a defensive coercion here beats a panic.
func sqlString(v driver.Value) (string, error) {
	if v == nil {
		return "", nil
	}
	switch s := v.(type) {
	case string:
		return s, nil
	case []byte:
		return string(s), nil
	default:
		return "", fmt.Errorf("want TEXT, got %T", v)
	}
}
