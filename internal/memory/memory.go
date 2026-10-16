// Package memory holds the schema-matching Go types for mom's durable
// memory store (MOM_IMPLEMENTATION_PLAN_v2.md §11 Durable Memory Schema,
// §12 SQLite Schema). It intentionally contains only struct definitions and
// enum validation helpers — the actual CRUD API (create/read/update/list)
// is a separate task (mom-bbw.5) built on top of the `memories`,
// `memory_tags`, `memory_evidence`, and `memory_relations` tables created
// by internal/db/migrations/0002_memories.sql.
package memory

import (
	"database/sql"
	"time"
)

// MemoryType is one of the seven durable memory types from §8.2/§11. It is
// stored as the `memories.type` column and enforced there by a CHECK
// constraint; Valid provides the same rule on the Go side.
type MemoryType string

const (
	TypeDecision         MemoryType = "decision"
	TypeConstraint       MemoryType = "constraint"
	TypeLearning         MemoryType = "learning"
	TypeAntiPattern      MemoryType = "anti-pattern"
	TypeConvention       MemoryType = "convention"
	TypeRejectedApproach MemoryType = "rejected-approach"
	TypeWorkstreamState  MemoryType = "workstream-state"
)

// Valid reports whether t is one of the seven recognized memory types.
func (t MemoryType) Valid() bool {
	switch t {
	case TypeDecision, TypeConstraint, TypeLearning, TypeAntiPattern,
		TypeConvention, TypeRejectedApproach, TypeWorkstreamState:
		return true
	default:
		return false
	}
}

// Creatable reports whether t may be assigned to a brand-new memory written
// through mom_remember/mom_supersede (or their CLI/daemon equivalents).
// This is a strict subset of Valid: TypeWorkstreamState is a recognized,
// fully readable/filterable type (existing rows keep working everywhere
// Valid is the rule -- mom_search/mom_get/mom_knows, Store.Get/Store.List)
// but is no longer something new memories may be created as, since
// mom_workstream_set -- the workstreams table mom_handoff actually reads --
// is the intended writer for that kind of data, not a memory row.
func (t MemoryType) Creatable() bool {
	return t.Valid() && t != TypeWorkstreamState
}

// Status is a memory's lifecycle state (§9 Memory Lifecycle, plus the
// `disputed` state introduced by §53's contradiction handling). It is
// stored as the `memories.status` column and enforced there by a CHECK
// constraint; Valid provides the same rule on the Go side.
type Status string

const (
	StatusCandidate   Status = "candidate"
	StatusVerified    Status = "verified"
	StatusActive      Status = "active"
	StatusSuperseded  Status = "superseded"
	StatusDeprecated  Status = "deprecated"
	StatusInvalidated Status = "invalidated"
	StatusDisputed    Status = "disputed"
)

// Valid reports whether s is one of the recognized lifecycle states.
func (s Status) Valid() bool {
	switch s {
	case StatusCandidate, StatusVerified, StatusActive, StatusSuperseded,
		StatusDeprecated, StatusInvalidated, StatusDisputed:
		return true
	default:
		return false
	}
}

// Importance is a coarse priority label for a memory (§11 shows it as a
// word like "high" in its YAML example). Stored as `memories.importance`,
// nullable, enforced there by a CHECK constraint when present.
type Importance string

const (
	ImportanceLow      Importance = "low"
	ImportanceMedium   Importance = "medium"
	ImportanceHigh     Importance = "high"
	ImportanceCritical Importance = "critical"
)

// Valid reports whether i is one of the recognized importance levels.
func (i Importance) Valid() bool {
	switch i {
	case ImportanceLow, ImportanceMedium, ImportanceHigh, ImportanceCritical:
		return true
	default:
		return false
	}
}

// Memory mirrors one row of the `memories` table (§11/§12). Fields that are
// nullable in the schema use sql.Null* types; id is a caller-supplied,
// human-facing string (e.g. "D041", "C012" per §10/§11) — uniqueness is
// enforced by the table's PRIMARY KEY, not by any logic here.
//
// Confidence is deliberately a plain string, not a typed enum: §11 lists it
// as a field distinct from Status, but the plan does not define a governed
// set of confidence values (its own example uses "verified", which is also
// a Status value, as a free label) — so it is left as caller-supplied text.
type Memory struct {
	ID           string
	Type         MemoryType
	Status       Status
	ProjectID    sql.NullString
	Organization sql.NullString
	Component    sql.NullString
	WorkstreamID sql.NullString
	Title        string
	Summary      string
	Body         sql.NullString
	Confidence   sql.NullString
	Importance   sql.NullString // holds an Importance value when set; see Importance.Valid
	SupersedesID sql.NullString

	CreatedAt  time.Time
	UpdatedAt  time.Time
	LastUsedAt sql.NullTime

	SuccessfulUses int
	HarmfulUses    int

	// Tags and Evidence are convenience fields, not columns of the
	// `memories` table itself: Store.Create writes them into the
	// `memory_tags`/`memory_evidence` tables alongside the memory row, and
	// Store.Get populates them by querying those tables. They let a caller
	// build and round-trip a memory plus its tags/evidence as one value
	// without a separate Tag/Evidence slice parameter on every CRUD method.
	Tags     []string
	Evidence []string
}

// Tag mirrors one row of the `memory_tags` table: a single tag attached to
// a memory. The pair (MemoryID, Tag) is the table's primary key.
type Tag struct {
	MemoryID string
	Tag      string
}

// Evidence mirrors one row of the `memory_evidence` table: a piece of
// supporting evidence (e.g. a test name or short description) attached to
// a memory.
type Evidence struct {
	ID        int64
	MemoryID  string
	Evidence  string
	CreatedAt time.Time
}

// Relation mirrors one row of the `memory_relations` table: a relation from
// one memory to another other than supersession, which is tracked
// separately via Memory.SupersedesID (§10/§11). RelationType is a
// free-form label, e.g. "related-to".
type Relation struct {
	ID              int64
	MemoryID        string
	RelatedMemoryID string
	RelationType    string
}
