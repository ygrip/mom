package memory

import (
	"context"
	"strings"
	"testing"
)

// TestAddCodepediaReference_RoundTripsVerbatim proves §56's "references
// survive round-trip": the exact codepedia:// string comes back unchanged
// via Get, and — since memory_evidence.evidence is the only place it is
// stored — nothing beyond that string is persisted (no Codepedia payload
// expansion).
func TestAddCodepediaReference_RoundTripsVerbatim(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D410")
	m.Evidence = nil
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	ref := "codepedia://class/AffiliateCampaignRepository"
	if err := s.AddCodepediaReference(ctx, m.ID, ref); err != nil {
		t.Fatalf("AddCodepediaReference: %v", err)
	}

	got, err := s.Get(ctx, m.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(got.Evidence) != 1 {
		t.Fatalf("Evidence = %v, want exactly 1 entry", got.Evidence)
	}
	if got.Evidence[0] != ref {
		t.Fatalf("Evidence[0] = %q, want %q (verbatim round-trip)", got.Evidence[0], ref)
	}
}

// TestAddCodepediaReference_RejectsNonCodepediaScheme proves the scheme
// check: a caller cannot use this method to attach arbitrary evidence text
// under a Codepedia-specific name.
func TestAddCodepediaReference_RejectsNonCodepediaScheme(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D411")
	m.Evidence = nil
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := s.AddCodepediaReference(ctx, m.ID, "not a codepedia reference"); err == nil {
		t.Fatalf("AddCodepediaReference with non-codepedia text: got nil error, want rejection")
	}

	got, err := s.Get(ctx, m.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(got.Evidence) != 0 {
		t.Fatalf("Evidence = %v, want empty (rejected reference must not be stored)", got.Evidence)
	}
}

// TestAddCodepediaReference_NoPayloadExpansion proves that even a
// large, dependency-graph-shaped string is stored only if it is itself the
// codepedia:// reference — Mom never fetches or expands what the reference
// points at, so the stored row is exactly the reference's own byte length,
// never larger.
func TestAddCodepediaReference_NoPayloadExpansion(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D412")
	m.Evidence = nil
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	ref := "codepedia://repo/github.com/org/project-beta"
	if err := s.AddCodepediaReference(ctx, m.ID, ref); err != nil {
		t.Fatalf("AddCodepediaReference: %v", err)
	}

	got, err := s.Get(ctx, m.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(got.Evidence) != 1 || len(got.Evidence[0]) != len(ref) {
		t.Fatalf("stored evidence = %v, want exactly one entry of length %d (the reference itself, no expanded payload)", got.Evidence, len(ref))
	}
	if strings.Contains(got.Evidence[0], "{") {
		t.Fatalf("stored evidence %q looks like an expanded JSON payload, want an opaque reference string", got.Evidence[0])
	}
}

func TestIsCodepediaReference(t *testing.T) {
	cases := []struct {
		s    string
		want bool
	}{
		{"codepedia://class/AffiliateCampaignRepository", true},
		{"codepedia://repo/github.com/org/project-beta", true},
		{"mom://decision/D041", false},
		{"just some evidence text", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsCodepediaReference(c.s); got != c.want {
			t.Errorf("IsCodepediaReference(%q) = %v, want %v", c.s, got, c.want)
		}
	}
}
