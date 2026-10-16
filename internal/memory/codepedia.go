// codepedia.go implements Codepedia reference storage (mom-1k1.1,
// MOM_IMPLEMENTATION_PLAN_v2.md §56 Codepedia Interoperability). Mom and
// Codepedia keep physically separate databases; Mom may only store an
// opaque codepedia:// reference string pointing at a Codepedia entity, never
// a copy of Codepedia's own source snapshots or dependency graphs.
//
// No new schema is needed for this: memory_evidence.evidence is already a
// free-text column with no shape constraint, and Store.AddEvidence/Get
// already write and round-trip it verbatim. AddCodepediaReference is a thin,
// named wrapper over that existing mechanism — it exists purely so a caller
// states its intent ("this is a Codepedia reference") and gets a cheap
// scheme check, not because storage needed anything new.
package memory

import (
	"context"
	"fmt"
	"strings"
)

// codepediaScheme is the URI scheme §56's examples use, e.g.
// "codepedia://class/AffiliateCampaignRepository".
const codepediaScheme = "codepedia://"

// IsCodepediaReference reports whether s is shaped like a codepedia:// URI.
// It is a plain prefix check, not a full URI parse — §56 does not define a
// formal grammar beyond the scheme, and Mom never interprets the reference
// beyond storing and returning it, so nothing more precise is needed.
func IsCodepediaReference(s string) bool {
	return strings.HasPrefix(s, codepediaScheme)
}

// AddCodepediaReference attaches ref to the memory identified by id via the
// existing evidence mechanism (AddEvidence), storing ref exactly as given —
// Mom never expands, fetches, or copies whatever ref points at. It returns
// an error if ref is not shaped like a codepedia:// reference, so a caller
// cannot accidentally use this method to smuggle in arbitrary evidence text
// under a Codepedia-specific name.
func (s *Store) AddCodepediaReference(ctx context.Context, id, ref string) error {
	if !IsCodepediaReference(ref) {
		return fmt.Errorf("memory: %q is not a codepedia:// reference", ref)
	}
	return s.AddEvidence(ctx, id, ref)
}
