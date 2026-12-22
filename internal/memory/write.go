// write.go holds the rules applied to memory content as it is written: secret
// redaction, duplicate detection, scope inheritance and content-only updates.
package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"mom/internal/db"
	"mom/internal/project"
	"mom/internal/redaction"
)

// redactContent masks likely secrets in every free-text field. Memories have
// no expiry and are injected into later prompts, so they need the same
// treatment as journaled events.
func redactContent(m *Memory) {
	m.Title = redaction.Redact(m.Title)
	m.Summary = redaction.Redact(m.Summary)
	m.Body.String = redaction.Redact(m.Body.String)
	for i, evidence := range m.Evidence {
		m.Evidence[i] = redaction.Redact(evidence)
	}
}

// InheritScope fills every scope field m leaves unset from old. A replacement
// with no stated project must not silently become global.
func (m *Memory) InheritScope(old *Memory) {
	if !m.ProjectID.Valid && !m.Organization.Valid {
		m.ProjectID = old.ProjectID
		m.Organization = old.Organization
	}
	// A component or workstream belongs to one project: do not carry it into
	// a replacement the caller moved elsewhere.
	if m.ProjectID != old.ProjectID {
		return
	}
	if !m.Component.Valid {
		m.Component = old.Component
	}
	if !m.WorkstreamID.Valid {
		m.WorkstreamID = old.WorkstreamID
	}
}

// CreateUnlessDuplicate stores m, or returns the id of a memory that already
// says exactly the same thing in the same scope. A retried write, or an agent
// recording one lesson twice, then costs no storage and no context.
func (s *Store) CreateUnlessDuplicate(ctx context.Context, m *Memory) (string, error) {
	if err := s.prepare(ctx, m); err != nil {
		return "", err
	}
	redactContent(m)
	stampTimes(m)

	storedID := m.ID
	err := db.RetryBusy(db.BusyRetryBudget, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memory: begin create transaction: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		existingID, err := findDuplicateTx(ctx, tx, m)
		if err != nil {
			return err
		}
		if existingID != "" {
			storedID = existingID
			if err := addMissingEvidenceTx(ctx, tx, existingID, m); err != nil {
				return err
			}
		} else if err := insertMemoryTx(ctx, tx, m); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("memory: commit create transaction: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return storedID, nil
}

// findDuplicateTx returns the id of a live memory with m's type, scope and
// text, or "". An unverified copy never stands in for a verified write.
func findDuplicateTx(ctx context.Context, tx *sql.Tx, m *Memory) (string, error) {
	projectID := m.ProjectID
	if projectID.Valid {
		key, err := project.ResolveAlias(ctx, tx, projectID.String)
		if err != nil {
			return "", err
		}
		projectID.String = key
	}

	var id string
	err := tx.QueryRowContext(ctx, `
		SELECT id FROM memories
		WHERE type = ? AND title = ? AND summary = ? AND body IS ?
			AND project_id IS ? AND organization IS ? AND component IS ? AND workstream_id IS ?
			AND status IN (?, ?, ?)
		ORDER BY created_at LIMIT 1`,
		string(m.Type), m.Title, m.Summary, m.Body,
		projectID, m.Organization, m.Component, m.WorkstreamID,
		string(m.Status), string(StatusVerified), string(StatusActive),
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("memory: find duplicate of %q: %w", m.Title, err)
	}
	return id, nil
}

// addMissingEvidenceTx attaches m's evidence that the stored memory id lacks,
// so a repeated write that brings new proof does not lose it.
func addMissingEvidenceTx(ctx context.Context, tx *sql.Tx, id string, m *Memory) error {
	for _, evidence := range m.Evidence {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO memory_evidence (memory_id, evidence, created_at)
			SELECT ?, ?, ?
			WHERE NOT EXISTS (SELECT 1 FROM memory_evidence WHERE memory_id = ? AND evidence = ?)`,
			id, evidence, m.CreatedAt, id, evidence,
		)
		if err != nil {
			return fmt.Errorf("memory: add evidence to %q: %w", id, err)
		}
	}
	return nil
}

// UpdateContent saves m's editable fields and leaves status alone, so an edit
// built from an earlier read cannot revive a memory invalidated since. m is
// updated with the stored status.
func (s *Store) UpdateContent(ctx context.Context, m *Memory) error {
	if err := validateContent(m.Title, m.Summary); err != nil {
		return fmt.Errorf("memory: update %q: %w", m.ID, err)
	}
	if err := validateImportance(m.Importance); err != nil {
		return fmt.Errorf("memory: update %q: %w", m.ID, err)
	}
	redactContent(m)
	m.UpdatedAt = time.Now().UTC()

	return db.RetryBusy(db.BusyRetryBudget, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memory: update %q: begin transaction: %w", m.ID, err)
		}
		defer func() { _ = tx.Rollback() }()

		var status string
		err = tx.QueryRowContext(ctx, `
			UPDATE memories SET
				title = ?, summary = ?, body = ?, importance = ?, confidence = ?,
				workstream_id = ?, component = ?, updated_at = ?
			WHERE id = ?
			RETURNING status`,
			m.Title, m.Summary, m.Body, m.Importance, m.Confidence,
			m.WorkstreamID, m.Component, m.UpdatedAt, m.ID,
		).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("memory: update %q: %w", m.ID, ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("memory: update %q: %w", m.ID, err)
		}
		m.Status = Status(status)

		if m.Status.AutomaticRetrievalEligible() {
			if err := bumpRevisionTx(ctx, tx); err != nil {
				return fmt.Errorf("memory: update %q: %w", m.ID, err)
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("memory: update %q: commit: %w", m.ID, err)
		}
		return nil
	})
}

// stampTimes fills the timestamps a new memory has not set itself.
func stampTimes(m *Memory) {
	now := time.Now().UTC()
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	if m.UpdatedAt.IsZero() {
		m.UpdatedAt = now
	}
}
