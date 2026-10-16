// supersede.go implements the supersession chain (mom-bbw.7) described in
// MOM_IMPLEMENTATION_PLAN_v2.md §10 (Supersession Model): append-only
// history where a memory is never mutated in place but replaced by a new
// row that points back at it via `memories.supersedes_id`, with the old
// row's status flipped to `superseded`. Normal retrieval (Store.List
// filtered by status, or the automatic-retrieval-eligible rule in
// lifecycle.go) then naturally shows only the active head of a chain,
// while History below reconstructs the full chain on demand.
package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"mom/internal/db"
)

// Supersede atomically replaces the memory identified by oldID with
// newMemory: it validates oldID exists and is currently StatusActive (the
// only state from which this operation is permitted — lifecycle.go's graph
// models `active -> superseded` as the supersession edge), stamps
// newMemory.SupersedesID to point at oldID, inserts newMemory, and
// transitions oldID to StatusSuperseded — all inside a single transaction.
// Either both writes land or neither does: there is never a window where
// oldID is still active while newMemory also exists.
//
// newMemory.Status is caller-specified (e.g. StatusActive to make it the
// new head, or StatusCandidate/StatusVerified for a not-yet-authoritative
// replacement) but must satisfy Status.Valid(), like any other Create.
// oldID's row is never modified beyond its status and updated_at — its
// content is preserved indefinitely per the append-only model.
func (s *Store) Supersede(ctx context.Context, oldID string, newMemory *Memory) (*Memory, error) {
	if err := s.prepare(ctx, newMemory); err != nil {
		return nil, fmt.Errorf("memory: supersede %q: %w", oldID, err)
	}

	now := time.Now().UTC()
	if newMemory.CreatedAt.IsZero() {
		newMemory.CreatedAt = now
	}
	if newMemory.UpdatedAt.IsZero() {
		newMemory.UpdatedAt = now
	}
	newMemory.SupersedesID = sql.NullString{String: oldID, Valid: true}

	err := db.RetryBusy(db.BusyRetryBudget, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memory: supersede %q: begin transaction: %w", oldID, err)
		}
		defer func() { _ = tx.Rollback() }()

		var oldStatus string
		err = tx.QueryRowContext(ctx, `SELECT status FROM memories WHERE id = ?`, oldID).Scan(&oldStatus)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("memory: supersede %q: %w", oldID, ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("memory: supersede %q: look up old memory: %w", oldID, err)
		}
		if Status(oldStatus) != StatusActive {
			return fmt.Errorf(
				"memory: supersede %q: old memory has status %q, must be %q to be superseded",
				oldID, oldStatus, StatusActive,
			)
		}

		if err := insertMemoryTx(ctx, tx, newMemory); err != nil {
			return fmt.Errorf("memory: supersede %q: %w", oldID, err)
		}

		res, err := tx.ExecContext(ctx,
			`UPDATE memories SET status = ?, updated_at = ? WHERE id = ?`,
			string(StatusSuperseded), now, oldID,
		)
		if err != nil {
			return fmt.Errorf("memory: supersede %q: mark old memory superseded: %w", oldID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("memory: supersede %q: rows affected: %w", oldID, err)
		}
		if n == 0 {
			return fmt.Errorf("memory: supersede %q: %w", oldID, ErrNotFound)
		}

		// Supersede is only ever called on a currently-active memory (checked
		// above), so it always changes what is currently active/eligible for
		// automatic retrieval, regardless of newMemory's own status — bump the
		// global knowledge revision (§52) unconditionally, atomically alongside
		// both writes above. See revision.go's package doc for the fuller
		// rationale and how this differs from Update/TransitionStatus's
		// status-conditional bumping.
		if err := bumpRevisionTx(ctx, tx); err != nil {
			return fmt.Errorf("memory: supersede %q: %w", oldID, err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("memory: supersede %q: commit: %w", oldID, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return newMemory, nil
}

// History returns the full supersession chain containing id, ordered
// oldest-to-newest: the earliest ancestor with no SupersedesID first, the
// current newest link (the active head, in the normal case) last. id may
// be any link in the chain — History walks backward via SupersedesID to
// find the root, then forward from there to find the current end,
// regardless of which link the caller passed in.
//
// It returns an error, rather than looping forever, if the supersedes_id
// links form a cycle (which should not happen through normal use of
// Supersede, but could result from corrupted or hand-edited data).
func (s *Store) History(ctx context.Context, id string) ([]*Memory, error) {
	start, err := s.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("memory: history %q: %w", id, err)
	}

	visited := map[string]bool{start.ID: true}

	// Walk backward from start to the root (the ancestor with no
	// SupersedesID), collecting ancestors nearest-first.
	var backward []*Memory
	cur := start
	for cur.SupersedesID.Valid {
		parentID := cur.SupersedesID.String
		if visited[parentID] {
			return nil, fmt.Errorf(
				"memory: history %q: cycle detected in supersession chain at %q", id, parentID,
			)
		}
		parent, err := s.Get(ctx, parentID)
		if err != nil {
			return nil, fmt.Errorf("memory: history %q: load ancestor %q: %w", id, parentID, err)
		}
		visited[parentID] = true
		backward = append(backward, parent)
		cur = parent
	}

	// Assemble oldest-to-newest: reverse(backward) then start.
	chain := make([]*Memory, 0, len(backward)+1)
	for i := len(backward) - 1; i >= 0; i-- {
		chain = append(chain, backward[i])
	}
	chain = append(chain, start)

	// Walk forward from start to whatever currently sits at the end of the
	// chain (the memory, if any, whose supersedes_id chases start's id,
	// then whichever memory chases that one, and so on).
	tailID := start.ID
	for {
		child, err := s.childOf(ctx, tailID)
		if err != nil {
			return nil, fmt.Errorf("memory: history %q: %w", id, err)
		}
		if child == nil {
			break
		}
		if visited[child.ID] {
			return nil, fmt.Errorf(
				"memory: history %q: cycle detected in supersession chain at %q", id, child.ID,
			)
		}
		visited[child.ID] = true
		chain = append(chain, child)
		tailID = child.ID
	}

	return chain, nil
}

// childOf returns the memory whose SupersedesID points at parentID, or nil
// if no memory supersedes parentID. If more than one memory points at
// parentID — which Supersede never produces, but hand-edited or corrupted
// data could — it deterministically picks the one with the smallest id
// rather than erroring, since resolving a branch is out of scope here.
func (s *Store) childOf(ctx context.Context, parentID string) (*Memory, error) {
	var childID string
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM memories WHERE supersedes_id = ? ORDER BY id LIMIT 1`, parentID,
	).Scan(&childID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find successor of %q: %w", parentID, err)
	}
	return s.Get(ctx, childID)
}

// ActiveHead returns the newest link in the supersession chain containing
// id — i.e. the last entry of History(ctx, id). It is a thin convenience
// wrapper, not a status filter: if the chain's newest link has since moved
// to a status other than StatusActive (e.g. deprecated or invalidated),
// ActiveHead still returns it, since "head of chain" and "currently active"
// are different questions and a caller that needs the latter should check
// the returned memory's Status itself.
func (s *Store) ActiveHead(ctx context.Context, id string) (*Memory, error) {
	chain, err := s.History(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("memory: active head %q: %w", id, err)
	}
	return chain[len(chain)-1], nil
}
