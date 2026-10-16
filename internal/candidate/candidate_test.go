package candidate

import (
	"testing"
	"time"

	"mom/internal/events"
)

func TestExtract_MatchesKnownSignalPhrases(t *testing.T) {
	now := time.Now()
	evs := []events.Event{
		events.NewPromptEvent("s1", "p1", "The root cause was a stale cache entry.", now),
		events.NewErrorEvent("s1", "p1", "we intentionally skip validation here", now),
		events.NewToolFailureEvent("s1", "p1", "Bash", "this failed because the port was in use", now),
		events.NewCommandEvent("s1", "p1", "echo hello", 0, now),
	}

	drafts := Extract(evs)
	if len(drafts) != 3 {
		t.Fatalf("expected 3 drafts, got %d: %+v", len(drafts), drafts)
	}
	if drafts[0].Signal != "root cause was" || drafts[0].EventType != events.EventPrompt {
		t.Errorf("unexpected first draft: %+v", drafts[0])
	}
	if drafts[1].Signal != "we intentionally" || drafts[1].EventType != events.EventError {
		t.Errorf("unexpected second draft: %+v", drafts[1])
	}
	if drafts[2].Signal != "this failed because" || drafts[2].EventType != events.EventToolFailure {
		t.Errorf("unexpected third draft: %+v", drafts[2])
	}
}

func TestExtract_NoSignalsProducesNoDrafts(t *testing.T) {
	now := time.Now()
	evs := []events.Event{
		events.NewPromptEvent("s1", "p1", "please add a new endpoint", now),
		events.NewCommandEvent("s1", "p1", "go build ./...", 0, now),
	}
	if drafts := Extract(evs); len(drafts) != 0 {
		t.Fatalf("expected 0 drafts, got %d: %+v", len(drafts), drafts)
	}
}

func TestExtract_IgnoresStructuredEventTypes(t *testing.T) {
	now := time.Now()
	// EventEdit/EventTest/EventGit/EventTurnEnd/EventSessionStart/
	// EventSessionEnd/EventCompact carry no scanned text field even when
	// their payload happens to contain a trigger phrase inside a
	// structured field mom-u2z.1 doesn't scan.
	evs := []events.Event{
		events.NewEditEvent("s1", "p1", []string{"root cause was here.go"}, now),
		events.NewTestEvent("s1", "p1", "go test", "must not fail", now),
		events.NewGitEvent("s1", "p1", "we intentionally commit", now),
	}
	if drafts := Extract(evs); len(drafts) != 0 {
		t.Fatalf("expected 0 drafts from structured-only events, got %d: %+v", len(drafts), drafts)
	}
}

func TestExtract_CaseInsensitiveMatch(t *testing.T) {
	now := time.Now()
	evs := []events.Event{
		events.NewPromptEvent("s1", "p1", "ROOT CAUSE WAS a typo", now),
	}
	if drafts := Extract(evs); len(drafts) != 1 {
		t.Fatalf("expected 1 draft for case-insensitive match, got %d", len(drafts))
	}
}

func TestTestBackedEvidence_FailEditPassSequence_Detected(t *testing.T) {
	now := time.Now()
	evs := []events.Event{
		events.NewTestEvent("s1", "p1", "go test ./...", "failed", now),
		events.NewEditEvent("s1", "p1", []string{"foo.go"}, now),
		events.NewTestEvent("s1", "p1", "go test ./...", "passed", now),
	}
	if got := TestBackedEvidence(evs); got == "" {
		t.Fatal("expected non-empty evidence for fail->edit->pass sequence")
	}
}

func TestTestBackedEvidence_PassWithoutPriorFailure_NotDetected(t *testing.T) {
	now := time.Now()
	evs := []events.Event{
		events.NewEditEvent("s1", "p1", []string{"foo.go"}, now),
		events.NewTestEvent("s1", "p1", "go test ./...", "passed", now),
	}
	if got := TestBackedEvidence(evs); got != "" {
		t.Fatalf("expected no evidence without a prior failure, got %q", got)
	}
}

func TestTestBackedEvidence_FailPassWithoutEdit_NotDetected(t *testing.T) {
	now := time.Now()
	evs := []events.Event{
		events.NewTestEvent("s1", "p1", "go test ./...", "failed", now),
		events.NewTestEvent("s1", "p1", "go test ./...", "passed", now),
	}
	if got := TestBackedEvidence(evs); got != "" {
		t.Fatalf("expected no evidence without an intervening edit, got %q", got)
	}
}

func TestTestBackedEvidence_DifferentCommandFailPass_NotDetected(t *testing.T) {
	now := time.Now()
	evs := []events.Event{
		events.NewTestEvent("s1", "p1", "go test ./a/...", "failed", now),
		events.NewEditEvent("s1", "p1", []string{"foo.go"}, now),
		events.NewTestEvent("s1", "p1", "go test ./b/...", "passed", now),
	}
	if got := TestBackedEvidence(evs); got != "" {
		t.Fatalf("expected no evidence for a different test command passing, got %q", got)
	}
}

func TestTextSimilarity_IdenticalText_IsOne(t *testing.T) {
	if got := TextSimilarity("we intentionally skip the cache warmup", "we intentionally skip the cache warmup"); got != 1.0 {
		t.Fatalf("TextSimilarity(identical) = %v, want 1.0", got)
	}
}

func TestTextSimilarity_Paraphrase_IsAboveThreshold(t *testing.T) {
	// Same underlying lesson, reworded — most tokens shared, a few
	// swapped/added, which is exactly the "near-duplicate" case
	// IsDuplicateText exists to catch.
	a := "we intentionally skip the cache warmup step on startup"
	b := "we intentionally skip the cache warmup during startup"
	got := TextSimilarity(a, b)
	if got < DuplicateThreshold {
		t.Fatalf("TextSimilarity(paraphrase) = %v, want >= %v", got, DuplicateThreshold)
	}
	if !IsDuplicateText(a, b) {
		t.Fatalf("IsDuplicateText(paraphrase) = false, want true (similarity %v)", got)
	}
}

func TestTextSimilarity_DistinctText_IsBelowThreshold(t *testing.T) {
	a := "we intentionally skip the cache warmup"
	b := "we intentionally skip validation for admin users"
	got := TextSimilarity(a, b)
	if got >= DuplicateThreshold {
		t.Fatalf("TextSimilarity(distinct) = %v, want < %v", got, DuplicateThreshold)
	}
	if IsDuplicateText(a, b) {
		t.Fatalf("IsDuplicateText(distinct) = true, want false (similarity %v)", got)
	}
}

func TestTextSimilarity_EmptyText_IsZero(t *testing.T) {
	if got := TextSimilarity("", "we intentionally skip the cache warmup"); got != 0 {
		t.Fatalf("TextSimilarity(empty, x) = %v, want 0", got)
	}
	if got := TextSimilarity("", ""); got != 0 {
		t.Fatalf("TextSimilarity(empty, empty) = %v, want 0", got)
	}
}

func TestTextSimilarity_CaseAndPunctuationInsensitive(t *testing.T) {
	a := "We intentionally skip the cache warmup!"
	b := "we INTENTIONALLY skip the cache warmup."
	if got := TextSimilarity(a, b); got != 1.0 {
		t.Fatalf("TextSimilarity(case/punctuation variant) = %v, want 1.0", got)
	}
}

func TestIsContradictory_NegationAsymmetry_SameSubject(t *testing.T) {
	a := "must not retry payment webhooks automatically"
	b := "retry webhooks automatically on failure for reliability"
	sim := TextSimilarity(a, b)
	if sim < ContradictionMinOverlap || sim >= DuplicateThreshold {
		t.Fatalf("TextSimilarity(a,b) = %v, want in [%v, %v) for this test to be meaningful", sim, ContradictionMinOverlap, DuplicateThreshold)
	}
	if !IsContradictory(a, b) {
		t.Fatalf("IsContradictory(%q, %q) = false, want true (negation asymmetry, similarity %v)", a, b, sim)
	}
}

func TestIsContradictory_SymmetricNegation_NotContradictory(t *testing.T) {
	a := "must not retry payment webhooks automatically"
	b := "should not retry webhooks without checking idempotency keys first"
	sim := TextSimilarity(a, b)
	if sim < ContradictionMinOverlap || sim >= DuplicateThreshold {
		t.Fatalf("TextSimilarity(a,b) = %v, want in [%v, %v) for this test to be meaningful", sim, ContradictionMinOverlap, DuplicateThreshold)
	}
	if IsContradictory(a, b) {
		t.Fatalf("IsContradictory(%q, %q) = true, want false (both sides negate, no asymmetry)", a, b)
	}
}

func TestIsContradictory_DistinctTopics_BelowOverlapBand_NotContradictory(t *testing.T) {
	a := "must not use global mutable state in the request handler"
	b := "always validate user input on the server side before persisting"
	if got := TextSimilarity(a, b); got >= ContradictionMinOverlap {
		t.Fatalf("TextSimilarity(a,b) = %v, want < %v for this test to be meaningful", got, ContradictionMinOverlap)
	}
	if IsContradictory(a, b) {
		t.Fatalf("IsContradictory(%q, %q) = true, want false (unrelated topics)", a, b)
	}
}

func TestIsContradictory_HighOverlap_IsDuplicateNotContradiction(t *testing.T) {
	a := "must not use approach A for payment retries"
	b := "use approach A for payment retries in production"
	sim := TextSimilarity(a, b)
	if sim < DuplicateThreshold {
		t.Fatalf("TextSimilarity(a,b) = %v, want >= %v for this test to be meaningful", sim, DuplicateThreshold)
	}
	if IsContradictory(a, b) {
		t.Fatalf("IsContradictory(%q, %q) = true, want false (overlap %v is duplicate-range, not contradiction-range, despite negation asymmetry)", a, b, sim)
	}
}

func TestIsReconstructableFact_BareRelationship_IsReconstructable(t *testing.T) {
	text := "FooService calls FooRepository"
	if !IsReconstructableFact(text) {
		t.Fatalf("IsReconstructableFact(%q) = false, want true (bare structural fact, no rationale)", text)
	}
}

func TestIsReconstructableFact_SameFactWithRationale_NotReconstructable(t *testing.T) {
	text := "FooService calls FooRepository directly instead of through the interface " +
		"because performance testing showed the interface indirection added 8ms per call"
	if IsReconstructableFact(text) {
		t.Fatalf("IsReconstructableFact(%q) = true, want false (carries non-obvious rationale)", text)
	}
}

func TestIsReconstructableFact_UnrelatedProse_NotReconstructable(t *testing.T) {
	text := "we intentionally keep the retry budget at 5 seconds"
	if IsReconstructableFact(text) {
		t.Fatalf("IsReconstructableFact(%q) = true, want false (not a bare X-verb-Y structural sentence)", text)
	}
}

func TestIsReconstructableFact_OtherStructuralVerbs_AreReconstructable(t *testing.T) {
	cases := []string{
		"OrderService depends on PaymentGateway",
		"AffiliateCampaignRepository implements CampaignRepository",
		"the RemoteDriverFactory extends BaseDriverFactory",
		"CheckoutHandler uses InventoryClient",
	}
	for _, text := range cases {
		if !IsReconstructableFact(text) {
			t.Errorf("IsReconstructableFact(%q) = false, want true", text)
		}
	}
}

func TestIsReconstructableFact_ConstraintOrHistoricalMarkers_NotReconstructable(t *testing.T) {
	cases := []string{
		"FooService must not call FooRepository from a background goroutine",
		"FooService calls FooRepository, but this previously caused a deadlock incident",
	}
	for _, text := range cases {
		if IsReconstructableFact(text) {
			t.Errorf("IsReconstructableFact(%q) = true, want false (carries constraint/historical signal)", text)
		}
	}
}

func TestIsReconstructableFact_Empty_NotReconstructable(t *testing.T) {
	if IsReconstructableFact("") {
		t.Fatalf("IsReconstructableFact(\"\") = true, want false")
	}
}
