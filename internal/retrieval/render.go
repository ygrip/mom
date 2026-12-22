// This file (mom-bbw.13) renders the final "[MOM]" context block that gets
// injected into an agent's prompt (§14 Context Budget, §15 Progressive
// Retrieval, §48 Final Product Shape). It is a pure formatting/budgeting
// layer on top of RetrieveEligible's already-ranked, already-count-capped
// []RankedResult — it does not touch the DB and does not re-rank anything.
package retrieval

import "strings"

// momHeader is the literal first line of every non-empty rendered block
// (§14/§48's example output).
const momHeader = "[MOM]"

// estimateTokens is a deliberately crude token-count approximation: roughly
// four characters per token, a common rule-of-thumb heuristic for English
// prose. It is NOT a real tokenizer (no BPE, no model-specific vocab) — pulling
// in a real one would be overkill for what this function needs, which is
// just a conservative-enough signal to guard a hard byte/word budget, not an
// exact accounting. Because it is an approximation, callers should treat
// "at hardMaxTokens" as "close enough to hardMaxTokens", not as a precise
// boundary.
func estimateTokens(s string) int {
	if s == "" {
		return 0
	}
	// Round up so that any non-empty text costs at least one token, and so
	// the estimate never under-counts a partial final "chunk" of runes.
	return (len(s) + 3) / 4
}

// renderEntry formats a single memory as the two-line block from §14's
// example: "<ID> · [<type>] <Title>" then the one-line Summary. Body is
// never consulted — only Type, Title and Summary are ever surfaced by this
// function, satisfying the "body text never appears in automatic output"
// acceptance criterion structurally (there is no code path here that reads
// r.Memory.Body at all).
//
// The type is included because the seven memory types are not read the
// same way: a "constraint" is something the reader must not violate, an
// "anti-pattern" is something they must not repeat, and a "learning" is
// merely useful. A title alone leaves that distinction to be guessed from
// wording, and it costs one bracketed word to state instead.
func renderEntry(r RankedResult) string {
	m := r.Memory
	title := truncate(m.Title, maxRenderedTitle)
	summary := truncate(m.Summary, maxRenderedSummary)
	return m.ID + " · [" + string(m.Type) + "] " + title + "\n" + summary
}

// Automatic context shows only the start of a long title or summary; mom_get
// returns the full text. Without this one oversized entry empties the block.
const (
	maxRenderedTitle   = 150
	maxRenderedSummary = 300
)

func truncate(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + "…"
}

// Render formats results into mom's automatic "[MOM]" context block,
// enforcing hardMaxTokens as an absolute ceiling on the rendered output's
// estimated token count.
//
// Behavior:
//
//   - No results -> "" (genuinely empty string, not a header with nothing
//     under it — §13.2's "return no memory context").
//
//   - Otherwise, entries are rendered in the order given (RetrieveEligible
//     already sorted them most-relevant-first and capped the count via
//     cfg.MaxMemories — Render does not re-sort or re-count) as
//     "[MOM]\n\n<entry>\n\n<entry>\n\n...", one blank line between entries,
//     each entry being exactly "<ID> · <Title>\n<Summary>". Body is never
//     included.
//
//   - targetTokens is advisory only: it documents the preferred size for
//     upstream tuning (e.g. how aggressively cfg.MaxMemories caps the ranked
//     list before it ever reaches Render) but Render does not truncate
//     merely for exceeding it — a result set that fits comfortably under
//     hardMaxTokens but over targetTokens is rendered in full, unmodified.
//
//   - hardMaxTokens is enforced strictly: entries are dropped one at a time
//     from the END of the list (never from the middle, never partially —
//     an entry is either wholly present or wholly absent) until the
//     estimated token count of the full rendered block is at or under
//     hardMaxTokens. If even the single first entry, alone, does not fit
//     under hardMaxTokens (a pathologically long title/summary — normal
//     one-line summaries are not expected to get anywhere close), that
//     entry is dropped too rather than emitting output that exceeds the
//     hard cap: the hard maximum is documented (§14/§48) as an absolute
//     ceiling with no stated exception, so "never exceed hard max" wins
//     over "always show at least one memory". In that pathological case
//     Render returns "" (the still-oversized header-only block is not an
//     acceptable substitute for real content, and dropping the entry is
//     equivalent to dropping every entry in the loop below).
//
// Determinism: Render has no hidden state, randomness, or time dependency —
// the same results slice and budget parameters always produce the same
// output string.
func Render(results []RankedResult, targetTokens, hardMaxTokens int) string {
	if len(results) == 0 {
		return ""
	}

	entries := make([]string, len(results))
	for i, r := range results {
		entries[i] = renderEntry(r)
	}

	// Drop whole trailing entries until the render fits, or nothing is left.
	for n := len(entries); n > 0; n-- {
		rendered := build(entries[:n])
		if estimateTokens(rendered) <= hardMaxTokens {
			return rendered
		}
	}

	return ""
}

// build joins already-formatted entries into the full "[MOM]" block.
func build(entries []string) string {
	var b strings.Builder
	b.WriteString(momHeader)
	for _, e := range entries {
		b.WriteString("\n\n")
		b.WriteString(e)
	}
	return b.String()
}

// RenderWithWorkstream extends Render to also inject a workstream summary
// (§22/§54, e.g. internal/workstream.Workstream.FormatContext's output)
// ahead of memory entries, inside the exact same hardMaxTokens ceiling — not
// a separate, additional budget. workstreamBlock is the caller's job to
// leave empty when no workstream is active/relevant for the current
// session's branch (see internal/daemon/dispatch.go's dispatchContext); an
// empty workstreamBlock makes this function behave identically to Render.
//
// Budget enforcement mirrors Render's: whole trailing memory entries are
// dropped first (never the workstream block, and never a partial entry)
// until the block fits under hardMaxTokens. This means an active workstream
// is prioritized over any given memory entry — a workstream that fits
// alongside zero memories still renders (header + workstream, no entries),
// which Render alone cannot express since it returns "" for zero results.
// If even the workstream block by itself does not fit under hardMaxTokens
// (a pathologically long current-work/next/blocked field), this falls back
// to plain Render, dropping the workstream entirely rather than exceeding
// the hard cap — the same "hard max always wins" rule Render documents.
func RenderWithWorkstream(results []RankedResult, workstreamBlock string, targetTokens, hardMaxTokens int) string {
	if workstreamBlock == "" {
		return Render(results, targetTokens, hardMaxTokens)
	}

	entries := make([]string, len(results))
	for i, r := range results {
		entries[i] = renderEntry(r)
	}

	for n := len(entries); n >= 0; n-- {
		rendered := buildWithWorkstream(workstreamBlock, entries[:n])
		if estimateTokens(rendered) <= hardMaxTokens {
			return rendered
		}
	}

	return Render(results, targetTokens, hardMaxTokens)
}

// buildWithWorkstream joins a workstream block and already-formatted memory
// entries into the full "[MOM]" block, workstream first.
func buildWithWorkstream(workstreamBlock string, entries []string) string {
	var b strings.Builder
	b.WriteString(momHeader)
	b.WriteString("\n\n")
	b.WriteString(workstreamBlock)
	for _, e := range entries {
		b.WriteString("\n\n")
		b.WriteString(e)
	}
	return b.String()
}
