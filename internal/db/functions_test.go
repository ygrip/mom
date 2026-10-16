package db

import (
	"path/filepath"
	"testing"
)

// TestLevenshteinSQLFunction proves the levenshtein(a, b) SQL function
// registered in functions.go actually works end to end through a real
// connection opened by Open -- not just internal/fuzzy.Levenshtein in
// isolation.
func TestLevenshteinSQLFunction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q) returned error: %v", path, err)
	}
	defer sqlDB.Close()

	cases := []struct {
		a, b string
		want int
	}{
		{"kitten", "sitting", 3},
		{"punokawan", "punakawan", 1},
	}

	for _, c := range cases {
		var got int
		if err := sqlDB.QueryRow("SELECT levenshtein(?, ?)", c.a, c.b).Scan(&got); err != nil {
			t.Fatalf("SELECT levenshtein(%q, %q): %v", c.a, c.b, err)
		}
		if got != c.want {
			t.Errorf("levenshtein(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
