package project

import (
	"reflect"
	"testing"
)

func TestKeyMatches(t *testing.T) {
	cases := []struct {
		name      string
		candidate string
		query     string
		want      bool
	}{
		{"exact match", "github.com/acme/widgets", "github.com/acme/widgets", true},
		{"bare segment match", "github.com/acme/widgets", "widgets", true},
		{"no match", "github.com/acme/widgets", "gadgets", false},
		{"segment substring but not suffix", "github.com/acme/widgets", "dgets", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := KeyMatches(c.candidate, c.query); got != c.want {
				t.Errorf("KeyMatches(%q, %q) = %v, want %v", c.candidate, c.query, got, c.want)
			}
		})
	}
}

func TestSuggestProjectKeys(t *testing.T) {
	t.Run("real motivating typo", func(t *testing.T) {
		got := SuggestProjectKeys("punokawan", []string{
			"github.com/acme/punakawan",
			"github.com/acme/totally-different",
		})
		want := []string{"github.com/acme/punakawan"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("SuggestProjectKeys = %v, want %v", got, want)
		}
	})

	t.Run("empty candidates returns nil", func(t *testing.T) {
		if got := SuggestProjectKeys("punokawan", nil); got != nil {
			t.Errorf("SuggestProjectKeys(_, nil) = %v, want nil", got)
		}
	})

	t.Run("distance beyond cap excluded", func(t *testing.T) {
		got := SuggestProjectKeys("punokawan", []string{"github.com/acme/totally-different"})
		if got != nil {
			t.Errorf("SuggestProjectKeys = %v, want nil (nothing close enough)", got)
		}
	})

	t.Run("full-key comparison when typed contains a slash", func(t *testing.T) {
		got := SuggestProjectKeys("github.com/acme/punokawan", []string{
			"github.com/acme/punakawan",
		})
		want := []string{"github.com/acme/punakawan"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("SuggestProjectKeys = %v, want %v", got, want)
		}
	})
}
