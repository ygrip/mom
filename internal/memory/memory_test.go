package memory

import "testing"

func TestMemoryType_Valid(t *testing.T) {
	valid := []MemoryType{
		TypeDecision, TypeConstraint, TypeLearning, TypeAntiPattern,
		TypeConvention, TypeRejectedApproach, TypeWorkstreamState,
	}
	if len(valid) != 7 {
		t.Fatalf("expected 7 memory types per §8.2, got %d", len(valid))
	}
	for _, mt := range valid {
		if !mt.Valid() {
			t.Errorf("MemoryType(%q).Valid() = false, want true", mt)
		}
	}

	invalid := []MemoryType{"", "bug", "Decision", "anti_pattern"}
	for _, mt := range invalid {
		if mt.Valid() {
			t.Errorf("MemoryType(%q).Valid() = true, want false", mt)
		}
	}
}

// TestMemoryType_Creatable asserts Creatable is Valid minus
// TypeWorkstreamState: mom_workstream_set, not mom_remember/mom_supersede,
// is the intended writer for that kind of data (mom-akp), but
// TypeWorkstreamState must remain Valid so existing rows and every
// read/filter path (mom_search, mom_get, mom_knows, Store.Get, Store.List)
// keep working.
func TestMemoryType_Creatable(t *testing.T) {
	creatable := []MemoryType{
		TypeDecision, TypeConstraint, TypeLearning, TypeAntiPattern,
		TypeConvention, TypeRejectedApproach,
	}
	for _, mt := range creatable {
		if !mt.Creatable() {
			t.Errorf("MemoryType(%q).Creatable() = false, want true", mt)
		}
	}

	if TypeWorkstreamState.Creatable() {
		t.Error("TypeWorkstreamState.Creatable() = true, want false -- it must not be creatable via mom_remember/mom_supersede")
	}
	if !TypeWorkstreamState.Valid() {
		t.Error("TypeWorkstreamState.Valid() = false, want true -- existing workstream-state rows must remain valid/readable")
	}

	notCreatable := []MemoryType{"", "bug", "Decision", "workstream-state"}
	for _, mt := range notCreatable {
		if mt.Creatable() {
			t.Errorf("MemoryType(%q).Creatable() = true, want false", mt)
		}
	}
}

func TestStatus_Valid(t *testing.T) {
	valid := []Status{
		StatusCandidate, StatusVerified, StatusActive, StatusSuperseded,
		StatusDeprecated, StatusInvalidated, StatusDisputed,
	}
	for _, s := range valid {
		if !s.Valid() {
			t.Errorf("Status(%q).Valid() = false, want true", s)
		}
	}

	invalid := []Status{"", "archived", "Active", "confirmed"}
	for _, s := range invalid {
		if s.Valid() {
			t.Errorf("Status(%q).Valid() = true, want false", s)
		}
	}
}

func TestImportance_Valid(t *testing.T) {
	valid := []Importance{ImportanceLow, ImportanceMedium, ImportanceHigh, ImportanceCritical}
	for _, imp := range valid {
		if !imp.Valid() {
			t.Errorf("Importance(%q).Valid() = false, want true", imp)
		}
	}

	invalid := []Importance{"", "urgent", "High", "none"}
	for _, imp := range invalid {
		if imp.Valid() {
			t.Errorf("Importance(%q).Valid() = true, want false", imp)
		}
	}
}
