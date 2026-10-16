package retrieval

import (
	"context"
	"reflect"
	"testing"

	"mom/internal/memory"
)

func TestQueryTerms_CleansPunctuationBeforeStopwords(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		{"How? (taxonomy), pagination!", []string{"taxonomy", "pagination"}},
		{"taxonomy / pagination — defaults", []string{"taxonomy", "pagination", "defaults"}},
		{"round-trip taxonomy_page_size config:value", []string{"round-trip", "taxonomy_page_size", "config:value"}},
		{"THE, of? and!", []string{"THE", "of", "and"}},
	}
	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			if got := queryTerms(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("queryTerms(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}

func TestSearch_QueryFormattingDoesNotDiluteRelevance(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	for _, fixture := range []struct{ id, title string }{
		{"Broad", "Taxonomy pagination defaults"},
		{"Narrow", "Taxonomy indexing"},
	} {
		m := baseMemory(fixture.id)
		m.Title = fixture.title
		if err := store.Create(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	baseline, err := Search(ctx, sqlDB, Query{Text: "taxonomy pagination"})
	if err != nil {
		t.Fatal(err)
	}
	if len(baseline) != 2 {
		t.Fatalf("baseline: got %d results, want 2", len(baseline))
	}
	for _, text := range []string{
		"How? taxonomy / pagination ?",
		"(taxonomy), pagination!",
		"taxonomy TAXONOMY pagination",
	} {
		t.Run(text, func(t *testing.T) {
			got, err := Search(ctx, sqlDB, Query{Text: text})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(baseline) {
				t.Fatalf("got %d results, want %d", len(got), len(baseline))
			}
			for i := range baseline {
				if got[i].Memory.ID != baseline[i].Memory.ID || got[i].LexicalRelevance != baseline[i].LexicalRelevance {
					t.Errorf("result %d = (%s, %g), want (%s, %g)", i,
						got[i].Memory.ID, got[i].LexicalRelevance,
						baseline[i].Memory.ID, baseline[i].LexicalRelevance)
				}
			}
		})
	}
}

func TestSearch_PunctuationOnlyReturnsNoMatches(t *testing.T) {
	sqlDB := newTestDB(t)
	for _, text := range []string{"?!", " / — + () \" "} {
		got, err := Search(context.Background(), sqlDB, Query{Text: text})
		if err != nil {
			t.Fatalf("Search(%q): %v", text, err)
		}
		if len(got) != 0 {
			t.Fatalf("Search(%q): got %d results, want none", text, len(got))
		}
	}
}
