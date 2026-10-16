package fuzzy

import "testing"

func TestLevenshtein(t *testing.T) {
	cases := []struct {
		name string
		a, b string
		want int
	}{
		{"identical", "kitten", "kitten", 0},
		{"both empty", "", "", 0},
		{"one empty", "", "abc", 3},
		{"other empty", "abc", "", 3},
		{"single substitution", "cat", "cot", 1},
		{"single insertion", "cat", "cats", 1},
		{"single deletion", "cats", "cat", 1},
		{"classic kitten/sitting", "kitten", "sitting", 3},
		{"real motivating typo", "punokawan", "punakawan", 1},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Levenshtein(c.a, c.b); got != c.want {
				t.Errorf("Levenshtein(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
			}
			if got := Levenshtein(c.b, c.a); got != c.want {
				t.Errorf("Levenshtein(%q, %q) = %d, want %d (symmetry)", c.b, c.a, got, c.want)
			}
		})
	}
}
