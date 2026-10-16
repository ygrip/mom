// fuzzy.go complements ValidateProjectID's write-side typo rejection with
// a read-side one: when an explicit --project/project_id value matches no
// project mom actually holds memory for, suggest the closest real ones.
package project

import (
	"sort"
	"strings"

	"mom/internal/fuzzy"
)

// maxSuggestDistance caps how different a candidate can be from typed and
// still be offered as a "did you mean" -- 3 comfortably covers a
// transposition, a doubled/dropped letter, or a couple of substitutions
// (e.g. "punokawan" vs "punakawan" is distance 1) without suggesting a
// genuinely unrelated project key.
const maxSuggestDistance = 3

// maxSuggestions caps how many candidates SuggestProjectKeys returns.
const maxSuggestions = 3

// KeyMatches reports whether candidate (an existing, real project key)
// matches query either exactly or as candidate's bare last "/"-delimited
// segment -- mirroring internal/retrieval.Search's SQL-level project_id
// filter and internal/retrieval.ScopeScore's ranking-time match, so a
// caller checking "does this project value already refer to something
// real" gets the identical answer either would.
func KeyMatches(candidate, query string) bool {
	return candidate == query || strings.HasSuffix(candidate, "/"+query)
}

// SuggestProjectKeys returns up to maxSuggestions of candidates whose edit
// distance from typed is smallest and within maxSuggestDistance, most
// similar first, for suggesting a correction once a caller has already
// established typed matches none of candidates (see KeyMatches). Returns
// nil if candidates is empty or nothing is close enough to plausibly be a
// typo rather than a genuinely different project.
//
// A typed value with no "/" (the common case -- callers naturally type a
// bare repo name) is compared against each candidate's own last segment
// rather than its full "host/owner/repo" key, so "punokawan" scores close
// to "github.com/acme/punakawan" instead of being swamped by the unrelated
// host/owner prefix; a typed value that does contain "/" is compared
// against the full candidate key.
func SuggestProjectKeys(typed string, candidates []string) []string {
	type scored struct {
		key      string
		distance int
	}
	compareAgainstSegment := !strings.Contains(typed, "/")

	var ranked []scored
	for _, c := range candidates {
		compareTo := c
		if compareAgainstSegment {
			compareTo = lastSegment(c)
		}
		if d := fuzzy.Levenshtein(typed, compareTo); d <= maxSuggestDistance {
			ranked = append(ranked, scored{key: c, distance: d})
		}
	}
	if len(ranked) == 0 {
		return nil
	}

	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].distance != ranked[j].distance {
			return ranked[i].distance < ranked[j].distance
		}
		return ranked[i].key < ranked[j].key
	})

	if len(ranked) > maxSuggestions {
		ranked = ranked[:maxSuggestions]
	}
	out := make([]string, len(ranked))
	for i, r := range ranked {
		out[i] = r.key
	}
	return out
}

func lastSegment(key string) string {
	if i := strings.LastIndex(key, "/"); i != -1 {
		return key[i+1:]
	}
	return key
}
