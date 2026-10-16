// memory_test.go covers buildMemory's --type validation for the "mom
// remember"/"mom supersede" CLI commands (mom-akp): the CLI shares
// internal/memory.MemoryType.Creatable() with the MCP/daemon write paths,
// so a workstream-state type must be rejected here too, before any store
// call is attempted.
package main

import (
	"testing"

	"mom/internal/memory"
)

// TestBuildMemory_WorkstreamStateType_Rejected proves buildMemory (shared
// by "mom remember" and "mom supersede") refuses --type=workstream-state:
// that type remains a recognized MemoryType (existing rows keep working)
// but is no longer creatable via the CLI, since "mom workstream-set" is the
// intended writer for that kind of data.
func TestBuildMemory_WorkstreamStateType_Rejected(t *testing.T) {
	f := &rememberFlags{
		typ:     string(memory.TypeWorkstreamState),
		status:  string(memory.StatusCandidate),
		title:   "Should not be created",
		summary: "Rejected before any store call.",
	}

	if _, err := buildMemory(f, "", ""); err == nil {
		t.Fatal("buildMemory with --type=workstream-state should have failed")
	}
}

// TestBuildMemory_CreatableTypes_Accepted is a control alongside the test
// above: every other §8.2 type must still be accepted by buildMemory.
func TestBuildMemory_CreatableTypes_Accepted(t *testing.T) {
	creatable := []memory.MemoryType{
		memory.TypeDecision, memory.TypeConstraint, memory.TypeLearning,
		memory.TypeAntiPattern, memory.TypeConvention, memory.TypeRejectedApproach,
	}
	for _, typ := range creatable {
		f := &rememberFlags{
			typ:     string(typ),
			status:  string(memory.StatusCandidate),
			title:   "t",
			summary: "s",
		}
		if _, err := buildMemory(f, "", ""); err != nil {
			t.Errorf("buildMemory with --type=%s: %v, want no error", typ, err)
		}
	}
}
