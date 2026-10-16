package retrieval

import (
	"database/sql"
	"strconv"
	"strings"
	"testing"

	"mom/internal/memory"
)

// newRanked builds a minimal RankedResult wrapping a memory with the given
// id/title/summary/body for use in Render tests, typed as a decision.
// Only the fields Render looks at (ID, Type, Title, Summary, Body) are
// populated deliberately, so a test failure that references Body proves
// Render actually read it, rather than some other field happening to be
// non-zero.
func newRanked(id, title, summary, body string) RankedResult {
	return newRankedTyped(id, memory.TypeDecision, title, summary, body)
}

// newRankedTyped is newRanked with an explicit memory type, for the tests
// that care which type label Render emits.
func newRankedTyped(id string, typ memory.MemoryType, title, summary, body string) RankedResult {
	m := &memory.Memory{
		ID:      id,
		Type:    typ,
		Title:   title,
		Summary: summary,
	}
	if body != "" {
		m.Body = sql.NullString{String: body, Valid: true}
	}
	return RankedResult{Result: Result{Memory: m}}
}

func TestRender_ZeroResultsIsEmptyString(t *testing.T) {
	got := Render(nil, 200, 500)
	if got != "" {
		t.Fatalf("Render(nil, ...) = %q, want empty string", got)
	}

	got = Render([]RankedResult{}, 200, 500)
	if got != "" {
		t.Fatalf("Render([]RankedResult{}, ...) = %q, want empty string", got)
	}
}

func TestRender_FormatsIDTitleSummaryNeverBody(t *testing.T) {
	secretBody := "THIS-BODY-TEXT-MUST-NEVER-APPEAR-IN-OUTPUT"
	results := []RankedResult{
		newRankedTyped("D041", memory.TypeDecision, "Remote driver selection", "Resolve driver mode before local browser construction.", secretBody),
		newRankedTyped("C012", memory.TypeConstraint, "Driver abstraction", "Browser implementations must remain behind DriverFactory.", ""),
	}

	got := Render(results, 200, 500)

	want := "[MOM]\n\n" +
		"D041 · [decision] Remote driver selection\n" +
		"Resolve driver mode before local browser construction.\n\n" +
		"C012 · [constraint] Driver abstraction\n" +
		"Browser implementations must remain behind DriverFactory."

	if got != want {
		t.Fatalf("Render output mismatch:\ngot:  %q\nwant: %q", got, want)
	}

	if strings.Contains(got, secretBody) {
		t.Fatalf("Render output contains Body text, which must never be surfaced: %q", got)
	}
	if !strings.HasPrefix(got, "[MOM]") {
		t.Fatalf("Render output must start with [MOM] header, got: %q", got)
	}
}

func TestRender_TruncatesByDroppingWholeTrailingEntries(t *testing.T) {
	// Build enough normal-sized entries that the full set exceeds a small
	// hard max, forcing truncation.
	var results []RankedResult
	for i := 0; i < 20; i++ {
		id := "M" + strconv.Itoa(i)
		results = append(results, newRanked(
			id,
			"Some reasonably descriptive title number "+strconv.Itoa(i),
			"A one line summary describing memory number "+strconv.Itoa(i)+" in enough detail to cost real tokens.",
			"",
		))
	}

	const hardMax = 50
	got := Render(results, 200, hardMax)

	if got == "" {
		t.Fatalf("expected some entries to survive truncation, got empty string")
	}
	if n := estimateTokens(got); n > hardMax {
		t.Fatalf("Render output estimated at %d tokens, want <= hardMax %d", n, hardMax)
	}

	// Every entry that appears must appear as a COMPLETE
	// "<ID> · <Title>\n<Summary>" block — never partially. Verify by
	// reconstructing each candidate entry's full text and checking it is
	// either wholly present or wholly absent (never a prefix/suffix of it
	// dangling in the output).
	for _, r := range results {
		full := renderEntry(r)
		present := strings.Contains(got, full)
		// A partial-line failure mode would manifest as the ID or title
		// appearing without its paired summary immediately following, or
		// vice versa. Since renderEntry glues them with a single "\n", a
		// Contains check on the whole block is exactly the "complete or
		// absent" test.
		if !present {
			if strings.Contains(got, r.Memory.ID) {
				t.Fatalf("entry %s appears partially in output (id found but not full entry): %q", r.Memory.ID, got)
			}
		}
	}

	// Truncation must drop from the END: the first entry must always survive
	// (it's the highest-ranked / first in the provided order).
	if !strings.Contains(got, renderEntry(results[0])) {
		t.Fatalf("expected first (highest-ranked) entry to survive truncation, output: %q", got)
	}
}

func TestRender_PathologicalSingleEntryExceedingHardMaxIsDropped(t *testing.T) {
	hugeSummary := strings.Repeat("word ", 1000) // ~5000 chars, way over any small hard max
	results := []RankedResult{
		newRanked("D999", "Pathologically long entry", hugeSummary, ""),
	}

	const hardMax = 50
	got := Render(results, 200, hardMax)

	if got != "" {
		t.Fatalf("expected pathological single entry exceeding hard max to be dropped (empty output), got %q (estimated %d tokens)", got, estimateTokens(got))
	}
}

func TestRender_Deterministic(t *testing.T) {
	results := []RankedResult{
		newRanked("D041", "Remote driver selection", "Resolve driver mode before local browser construction.", ""),
		newRanked("C012", "Driver abstraction", "Browser implementations must remain behind DriverFactory.", ""),
	}

	first := Render(results, 200, 500)
	second := Render(results, 200, 500)

	if first != second {
		t.Fatalf("Render is not deterministic:\nfirst:  %q\nsecond: %q", first, second)
	}
}

func TestRender_ComfortablyUnderBudgetRendersEverythingUnmodified(t *testing.T) {
	results := []RankedResult{
		newRanked("D041", "Remote driver selection", "Resolve driver mode before local browser construction.", ""),
		newRanked("C012", "Driver abstraction", "Browser implementations must remain behind DriverFactory.", ""),
	}

	got := Render(results, 200, 500)

	for _, r := range results {
		if !strings.Contains(got, renderEntry(r)) {
			t.Fatalf("expected entry %s to be present unmodified in output: %q", r.Memory.ID, got)
		}
	}
	if n := estimateTokens(got); n > 500 {
		t.Fatalf("estimated %d tokens, want <= 500", n)
	}
}

func TestRenderWithWorkstream_EmptyBlockMatchesRender(t *testing.T) {
	results := []RankedResult{
		newRanked("D041", "Remote driver selection", "Resolve driver mode before local browser construction.", ""),
	}

	want := Render(results, 200, 500)
	got := RenderWithWorkstream(results, "", 200, 500)
	if got != want {
		t.Fatalf("RenderWithWorkstream with empty block = %q, want identical to Render() = %q", got, want)
	}
}

func TestRenderWithWorkstream_InjectsWorkstreamAheadOfEntries(t *testing.T) {
	results := []RankedResult{
		newRanked("D041", "Remote driver selection", "Resolve driver mode before local browser construction.", ""),
	}
	block := "Current work:\nRemote Selenium Grid support.\n\nNext:\nVerify RemoteWebDriver creation path.\n\nBlocked:\nNone."

	got := RenderWithWorkstream(results, block, 200, 500)

	want := "[MOM]\n\n" + block + "\n\n" +
		"D041 · [decision] Remote driver selection\nResolve driver mode before local browser construction."
	if got != want {
		t.Fatalf("RenderWithWorkstream output mismatch:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestRenderWithWorkstream_ActiveWorkstreamWithZeroMemoriesStillRenders(t *testing.T) {
	block := "Current work:\nSomething.\n\nNext:\nSomething else.\n\nBlocked:\nNone."

	got := RenderWithWorkstream(nil, block, 200, 500)

	want := "[MOM]\n\n" + block
	if got != want {
		t.Fatalf("RenderWithWorkstream(nil results, block, ...) = %q, want %q", got, want)
	}
}

func TestRenderWithWorkstream_IrrelevantOrInactiveInjectsNothing(t *testing.T) {
	results := []RankedResult{
		newRanked("D041", "Remote driver selection", "Resolve driver mode before local browser construction.", ""),
	}

	// The empty-block contract is how dispatchContext represents "no
	// active/relevant workstream" (see activeWorkstreamContext) — this test
	// documents that RenderWithWorkstream then injects zero workstream-
	// related content, identical to plain Render.
	got := RenderWithWorkstream(results, "", 200, 500)
	if strings.Contains(got, "Current work:") || strings.Contains(got, "Blocked:") {
		t.Fatalf("expected no workstream content injected for an empty block, got %q", got)
	}
}

func TestRenderWithWorkstream_CombinedRenderRespectsHardBudget(t *testing.T) {
	// A verbose workstream plus many memories: the combined render must
	// still respect the single shared hardMaxTokens ceiling, dropping
	// trailing memory entries (never the workstream block) to fit.
	block := "Current work:\n" + strings.Repeat("work ", 5) +
		"\n\nNext:\n" + strings.Repeat("next ", 5) +
		"\n\nBlocked:\nNone."

	var results []RankedResult
	for i := 0; i < 20; i++ {
		id := "M" + strconv.Itoa(i)
		results = append(results, newRanked(
			id,
			"Some reasonably descriptive title number "+strconv.Itoa(i),
			"A one line summary describing memory number "+strconv.Itoa(i)+" in enough detail to cost real tokens.",
			"",
		))
	}

	const hardMax = 100
	got := RenderWithWorkstream(results, block, 200, hardMax)

	if n := estimateTokens(got); n > hardMax {
		t.Fatalf("RenderWithWorkstream output estimated at %d tokens, want <= hardMax %d", n, hardMax)
	}
	if !strings.Contains(got, "Current work:") {
		t.Fatalf("expected workstream block to survive truncation over trailing memory entries, got %q", got)
	}
}

func TestRenderWithWorkstream_PathologicalWorkstreamFallsBackToRender(t *testing.T) {
	results := []RankedResult{
		newRanked("D041", "Remote driver selection", "Resolve driver mode before local browser construction.", ""),
	}
	hugeBlock := "Current work:\n" + strings.Repeat("word ", 1000) + "\n\nNext:\nNone.\n\nBlocked:\nNone."

	const hardMax = 50
	got := RenderWithWorkstream(results, hugeBlock, 200, hardMax)

	want := Render(results, 200, hardMax)
	if got != want {
		t.Fatalf("expected fallback to plain Render() when workstream alone exceeds hard max:\ngot:  %q\nwant: %q", got, want)
	}
	if n := estimateTokens(got); n > hardMax {
		t.Fatalf("estimated %d tokens, want <= hardMax %d", n, hardMax)
	}
}
