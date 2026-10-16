// Package candidate implements conservative candidate-memory extraction at
// turn boundaries (MOM_IMPLEMENTATION_PLAN_v2.md §20, §35 Phase 2). It is
// deliberately simple: a case-insensitive substring scan for a small,
// hand-picked set of signal phrases over the free-text fields of a turn's
// journaled events (prompt text, error messages, tool-failure reasons,
// command text) — not NLP, not per-edit, and never auto-injected into
// automatic context (a candidate-status memory is already excluded from
// AutomaticRetrievalEligible, per mom-n2k.3).
//
// This package only detects and drafts; it does not decide whether a draft
// should exist (that is the caller's job, gated by config.Learning.
// AutoCandidates). It does provide the lexical-similarity primitive
// (TextSimilarity/IsDuplicateText) the caller uses to recognize a
// near-duplicate of an already-drafted candidate (§58 M6 "duplicate
// detection", mom-u2z.3) — see those functions' doc comments.
package candidate

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"mom/internal/events"
)

// TriggerPhrases are the conservative extraction signals from §20. Matching
// is case-insensitive substring containment against a turn's event text —
// intentionally crude, matching the plan's own framing of "possible
// signals" for a first, conservative pass.
var TriggerPhrases = []string{
	"root cause was",
	"we intentionally",
	"must not",
	"this failed because",
	"keep x because",
	"previous implementation",
	"reverted because",
}

// Draft is one candidate memory worth of extracted signal, not yet
// persisted. The caller is responsible for turning this into a
// memory.Memory (assigning an ID, project scope, etc.) and creating it with
// memory.StatusCandidate.
type Draft struct {
	// Signal is the trigger phrase that matched.
	Signal string
	// Source is the event text the signal was found in, used verbatim as
	// the candidate's summary — extraction does no summarization.
	Source string
	// EventType is the journaled event type Source came from (e.g.
	// "prompt", "error"), kept for evidence/debugging.
	EventType events.EventType
}

// eventText returns the free-text field of ev worth scanning, and whether
// ev has one at all. Only fields that can plausibly carry the kind of
// prose §20's signals appear in are scanned — structured fields like
// files_touched or exit_code are not.
func eventText(ev events.Event) (string, bool) {
	var key string
	switch ev.Type {
	case events.EventPrompt:
		key = "prompt"
	case events.EventError:
		key = "message"
	case events.EventToolFailure:
		key = "reason"
	case events.EventCommand:
		key = "command"
	default:
		return "", false
	}
	text, ok := ev.Payload[key].(string)
	if !ok || strings.TrimSpace(text) == "" {
		return "", false
	}
	return text, true
}

// Extract scans evs for §20's trigger phrases and returns one Draft per
// matching (event, phrase) pair. Order matches evs' order; a single event
// containing multiple phrases yields multiple Drafts.
func Extract(evs []events.Event) []Draft {
	var drafts []Draft
	for _, ev := range evs {
		text, ok := eventText(ev)
		if !ok {
			continue
		}
		lower := strings.ToLower(text)
		for _, phrase := range TriggerPhrases {
			if strings.Contains(lower, phrase) {
				drafts = append(drafts, Draft{
					Signal:    phrase,
					Source:    text,
					EventType: ev.Type,
				})
			}
		}
	}
	return drafts
}

// TestBackedEvidence scans evs for §21.3's promotion signal: an
// EventTest with status "failed" for some command, an EventEdit
// somewhere after it, and a later EventTest with status "passed" for the
// *same* command. It returns a short human-readable description of the
// sequence when found, or "" when no such sequence exists in evs.
//
// This is deliberately crude — a single flag per command tracking "have we
// seen an edit since this command's last failure" — matching §35's framing
// of test-aware evidence as "detect patterns such as failing test -> code
// change -> passing test", not a precise causal analysis of which edit
// fixed which test.
func TestBackedEvidence(evs []events.Event) string {
	editSinceFailure := map[string]bool{}

	for _, ev := range evs {
		switch ev.Type {
		case events.EventEdit:
			for cmd := range editSinceFailure {
				editSinceFailure[cmd] = true
			}
		case events.EventTest:
			command, _ := ev.Payload["command"].(string)
			status, _ := ev.Payload["status"].(string)
			if command == "" {
				continue
			}
			switch status {
			case "failed":
				editSinceFailure[command] = false
			case "passed":
				if edited, tracked := editSinceFailure[command]; tracked && edited {
					delete(editSinceFailure, command)
					return fmt.Sprintf("test %q failed, was edited, then passed", command)
				}
			}
		}
	}
	return ""
}

// DuplicateThreshold is the minimum token-overlap (Jaccard) similarity two
// candidate summaries must reach to be treated as the same underlying
// lesson rather than two distinct ones (§58 M6 "duplicate detection").
// Chosen conservatively high: two summaries must share most of their
// content, not just a handful of common words, before they are merged — a
// false-positive merge silently collapses two distinct lessons into one,
// which is worse than occasionally leaving a genuine near-duplicate as its
// own candidate for mom-u2z.5's review flow to catch instead.
const DuplicateThreshold = 0.6

// tokenize lowercases s and splits it into a set of contiguous
// letter/digit runs, dropping punctuation and whitespace. It is
// deliberately crude — no stemming, no stopword removal — matching this
// package's existing "simple substring scan, not NLP" philosophy (see the
// package doc comment).
func tokenize(s string) map[string]bool {
	tokens := map[string]bool{}
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			tokens[strings.ToLower(b.String())] = true
			b.Reset()
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

// TextSimilarity returns the Jaccard similarity (|intersection| / |union|
// of each text's token set) between a and b: 1.0 for texts with identical
// token sets, 0.0 when either is empty (of tokens) or they share no
// tokens at all.
func TextSimilarity(a, b string) float64 {
	ta, tb := tokenize(a), tokenize(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	intersection := 0
	for t := range ta {
		if tb[t] {
			intersection++
		}
	}
	union := len(ta) + len(tb) - intersection
	if union == 0 {
		return 0
	}
	return float64(intersection) / float64(union)
}

// IsDuplicateText reports whether a and b are lexically similar enough
// (per DuplicateThreshold) to be treated as the same underlying lesson.
func IsDuplicateText(a, b string) bool {
	return TextSimilarity(a, b) >= DuplicateThreshold
}

// ContradictionMinOverlap is the minimum token-overlap (Jaccard) similarity
// two candidate summaries must reach before IsContradictory considers them
// "about the same subject" at all (§53 Parallel-Agent Conflict Handling).
// It sits below DuplicateThreshold: a pair whose overlap already clears
// DuplicateThreshold is a near-duplicate, not a conflict, and
// IsContradictory always returns false in that band — the caller is
// expected to run duplicate detection first and only fall through to
// contradiction detection when it found no duplicate (see
// internal/daemon's createCandidates).
const ContradictionMinOverlap = 0.2

// negationMarkers are short, case-insensitive substrings whose presence
// signals a negated/prohibitive framing ("must not do X", "never do X") as
// opposed to an affirmative one ("do X", "we intentionally do X"). This is
// not general sentiment analysis — it is scoped to the kind of decision-
// framing language candidate.TriggerPhrases already selects for, since
// every candidate this package drafts starts from one of those seven fixed
// phrases rather than arbitrary free text.
var negationMarkers = []string{
	"must not", "should not", "never", "don't", "do not", "n't",
	"avoid", "no longer", "stop using", "not to",
}

// negationCount returns how many of negationMarkers appear (case-
// insensitive substring match) in text.
func negationCount(text string) int {
	lower := strings.ToLower(text)
	n := 0
	for _, marker := range negationMarkers {
		if strings.Contains(lower, marker) {
			n++
		}
	}
	return n
}

// IsContradictory reports whether a and b are a "plausible conflict" per
// §53: about the same subject (token overlap in
// [ContradictionMinOverlap, DuplicateThreshold), so related enough to be
// discussing the same topic but not so similar they are the same lesson)
// AND asymmetric in negation — exactly one of a, b contains a negation
// marker the other lacks (e.g. "must not use global state" vs "use global
// state here because it's simpler").
//
// Known limitation, stated plainly rather than overclaimed: this only
// catches conflicts expressed as a negated/affirmative pair. A same-
// polarity mutually-exclusive conflict like §53's own worked example
// ("use approach A" vs "use approach B") is NOT detected by this heuristic
// — both sides are affirmative, so there is no negation asymmetry to key
// off. Enumerating or inferring "A and B are mutually exclusive
// alternatives" in general text is a semantic-understanding problem well
// beyond a lexical heuristic, and out of proportion for MVP; distinguishing
// mutually-exclusive alternatives is left as a documented gap rather than
// built with unjustified precision. What this DOES catch: any conflict
// where one side explicitly prohibits/negates what the other side does or
// recommends — a large share of real conflicts, since most of
// TriggerPhrases' seven signals are themselves prohibitive/decision-framing
// language ("must not", "we intentionally", "keep X because").
func IsContradictory(a, b string) bool {
	sim := TextSimilarity(a, b)
	if sim < ContradictionMinOverlap || sim >= DuplicateThreshold {
		return false
	}
	negA, negB := negationCount(a) > 0, negationCount(b) > 0
	return negA != negB
}

// reconstructableFactPattern matches a bare code-structure relationship
// sentence: two identifier-like names joined by a small fixed set of
// structural relationship verbs (calls, depends on, implements, extends,
// uses, imports, wraps, invokes), optionally followed by a trailing clause.
// It is anchored to the start of the text (allowing an optional leading
// article) since §56's own example, "FooService calls FooRepository", is a
// short declarative sentence, not a clause buried inside a longer one.
var reconstructableFactPattern = regexp.MustCompile(
	`(?i)^(?:the\s+)?[A-Za-z][A-Za-z0-9_.]*\s+(?:calls|depends on|implements|extends|uses|imports|wraps|invokes)\s+[A-Za-z][A-Za-z0-9_.]*\b`,
)

// rationaleMarkers are substrings whose presence signals the sentence
// carries something beyond a bare structural fact: a reason ("because",
// "since", "in order to", "to avoid", "due to"), a constraint ("must",
// "should", "required", "not allowed"), or historical/experiential framing
// ("previously", "historically", "after", "regression", "incident",
// "failed", "learned"). Any one of these turns "X calls Y" from a cheaply
// reconstructable fact into something worth Mom's durable storage per §56's
// rule: "reject it as durable Mom memory unless the entry captures
// non-obvious rationale, a constraint, or historical experience."
var rationaleMarkers = []string{
	"because", "since", "in order to", "to avoid", "due to",
	"must", "should", "required", "not allowed", "instead of",
	"previously", "historically", "after", "regression", "incident",
	"failed", "learned", "discovered", "found that",
}

// hasRationaleSignal reports whether text contains any of rationaleMarkers
// (case-insensitive substring match).
func hasRationaleSignal(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range rationaleMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// IsReconstructableFact reports whether text is a bare code-structure fact
// that Codepedia or direct repository inspection could cheaply reconstruct
// (§56 Codepedia Interoperability), and therefore should never become a
// durable Mom candidate on its own — e.g. "FooService calls FooRepository".
// It returns false (i.e. the text is durable-memory-worthy) as soon as any
// rationaleMarkers signal is present, even alongside a matching structural
// pattern — "FooService calls FooRepository directly instead of through the
// interface because performance testing showed 8ms of overhead" is NOT a
// reconstructable fact, since it carries the non-obvious rationale §56
// explicitly carves out.
//
// Known limitation, stated plainly: this is a lexical pattern match against
// the candidate's own wording, not real code-relationship verification —
// it never checks whether the named relationship actually holds in the
// repository, and it only recognizes the fixed small set of structural
// verbs and rationale markers above. A bare fact phrased with an
// unrecognized verb, or a genuine rationale phrased without any of the
// listed markers, will not be caught either way. This is intentional,
// proportionate MVP scope, not an oversight.
func IsReconstructableFact(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	if !reconstructableFactPattern.MatchString(text) {
		return false
	}
	return !hasRationaleSignal(text)
}
