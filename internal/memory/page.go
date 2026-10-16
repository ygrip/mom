package memory

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrInvalidPageToken marks a malformed or semantically invalid browse cursor.
var ErrInvalidPageToken = errors.New("memory: invalid page token")

// BrowseRequest describes either a first page or a continuation page. A
// continuation must carry only PageToken because the token restores all query
// state needed to keep cursor semantics stable.
type BrowseRequest struct {
	ProjectID string
	Status    *Status
	Limit     int
	PageToken string
}

// BrowseItem is the intentionally small projection needed by list surfaces.
type BrowseItem struct {
	ID     string
	Title  string
	Status Status
}

// BrowsePage is one newest-first keyset page of memories.
type BrowsePage struct {
	Items        []BrowseItem
	NextPage     string
	PreviousPage string
}

type pageDirection string

const (
	pageDirectionForward  pageDirection = "forward"
	pageDirectionBackward pageDirection = "backward"
	pageTokenVersion                    = 1
)

type pageToken struct {
	Version   int           `json:"version"`
	Direction pageDirection `json:"direction"`
	ProjectID string        `json:"project_id"`
	Status    *Status       `json:"status,omitempty"`
	Limit     int           `json:"limit"`
	UpdatedAt string        `json:"updated_at"`
	ID        string        `json:"id"`
}

type browseQuery struct {
	projectID string
	status    *Status
	limit     int
	direction pageDirection
	updatedAt time.Time
	id        string
	first     bool
}

// Browse returns a newest-first page ordered by updated_at DESC, id DESC.
// It projects only listing fields, never loading body, evidence, or tags.
func (s *Store) Browse(ctx context.Context, req BrowseRequest) (BrowsePage, error) {
	q, err := browseRequest(req)
	if err != nil {
		return BrowsePage{}, err
	}

	rows, more, err := s.browseItems(ctx, q)
	if err != nil {
		return BrowsePage{}, err
	}
	if len(rows) == 0 {
		return BrowsePage{Items: []BrowseItem{}}, nil
	}

	items := make([]BrowseItem, len(rows))
	for i, row := range rows {
		items[i] = row.BrowseItem
	}
	page := BrowsePage{Items: items}
	hasNext := more
	hasPrevious := !q.first
	if q.direction == pageDirectionBackward {
		hasNext = true
		hasPrevious = more
	}
	if hasNext {
		last := rows[len(rows)-1]
		page.NextPage, err = encodePageToken(pageToken{
			Version: pageTokenVersion, Direction: pageDirectionForward,
			ProjectID: q.projectID, Status: q.status, Limit: q.limit,
			UpdatedAt: last.updatedAt.UTC().Format(time.RFC3339Nano), ID: last.ID,
		})
		if err != nil {
			return BrowsePage{}, err
		}
	}
	if hasPrevious {
		first := rows[0]
		page.PreviousPage, err = encodePageToken(pageToken{
			Version: pageTokenVersion, Direction: pageDirectionBackward,
			ProjectID: q.projectID, Status: q.status, Limit: q.limit,
			UpdatedAt: first.updatedAt.UTC().Format(time.RFC3339Nano), ID: first.ID,
		})
		if err != nil {
			return BrowsePage{}, err
		}
	}
	return page, nil
}

func browseRequest(req BrowseRequest) (browseQuery, error) {
	if req.PageToken != "" {
		if req.ProjectID != "" || req.Status != nil || req.Limit != 0 {
			return browseQuery{}, invalidPageToken("page token cannot be combined with project, status, or limit")
		}
		token, err := decodePageToken(req.PageToken)
		if err != nil {
			return browseQuery{}, err
		}
		updatedAt, err := time.Parse(time.RFC3339Nano, token.UpdatedAt)
		if err != nil || updatedAt.IsZero() {
			return browseQuery{}, invalidPageToken("invalid boundary timestamp")
		}
		return browseQuery{
			projectID: token.ProjectID, status: token.Status, limit: token.Limit,
			direction: token.Direction, updatedAt: updatedAt, id: token.ID,
		}, nil
	}
	if strings.TrimSpace(req.ProjectID) == "" {
		return browseQuery{}, fmt.Errorf("memory: browse: project id is required")
	}
	if req.Limit <= 0 {
		return browseQuery{}, fmt.Errorf("memory: browse: limit must be positive")
	}
	if req.Status != nil && !req.Status.Valid() {
		return browseQuery{}, fmt.Errorf("memory: browse: invalid status %q", *req.Status)
	}
	return browseQuery{projectID: req.ProjectID, status: req.Status, limit: req.Limit, first: true}, nil
}

type browseRow struct {
	BrowseItem
	updatedAt time.Time
}

func (s *Store) browseItems(ctx context.Context, q browseQuery) ([]browseRow, bool, error) {
	query := `SELECT id, title, status, updated_at FROM memories WHERE project_id = ?`
	args := []any{q.projectID}
	if q.status != nil {
		query += " AND status = ?"
		args = append(args, string(*q.status))
	}
	if !q.first {
		if q.direction == pageDirectionForward {
			query += " AND (updated_at < ? OR (updated_at = ? AND id < ?))"
		} else {
			query += " AND (updated_at > ? OR (updated_at = ? AND id > ?))"
		}
		args = append(args, q.updatedAt, q.updatedAt, q.id)
	}
	if q.direction == pageDirectionBackward {
		query += " ORDER BY updated_at ASC, id ASC"
	} else {
		query += " ORDER BY updated_at DESC, id DESC"
	}
	query += " LIMIT ?"
	args = append(args, q.limit+1)

	result, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("memory: browse: %w", err)
	}
	defer result.Close()

	rows := make([]browseRow, 0, q.limit)
	for result.Next() {
		var row browseRow
		var status string
		if err := result.Scan(&row.ID, &row.Title, &status, &row.updatedAt); err != nil {
			return nil, false, fmt.Errorf("memory: browse: scan row: %w", err)
		}
		row.Status = Status(status)
		rows = append(rows, row)
	}
	if err := result.Err(); err != nil {
		return nil, false, fmt.Errorf("memory: browse: read rows: %w", err)
	}

	more := len(rows) > q.limit
	if more {
		rows = rows[:q.limit]
	}
	if q.direction == pageDirectionBackward {
		reverseBrowseRows(rows)
	}
	return rows, more, nil
}

func reverseBrowseRows(rows []browseRow) {
	for left, right := 0, len(rows)-1; left < right; left, right = left+1, right-1 {
		rows[left], rows[right] = rows[right], rows[left]
	}
}

func encodePageToken(token pageToken) (string, error) {
	payload, err := json.Marshal(token)
	if err != nil {
		return "", fmt.Errorf("memory: encode page token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(payload), nil
}

func decodePageToken(raw string) (pageToken, error) {
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return pageToken{}, invalidPageToken("malformed encoding")
	}
	var token pageToken
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&token); err != nil {
		return pageToken{}, invalidPageToken("malformed payload")
	}
	if token.Version != pageTokenVersion {
		return pageToken{}, invalidPageToken("unknown version")
	}
	if token.Direction != pageDirectionForward && token.Direction != pageDirectionBackward {
		return pageToken{}, invalidPageToken("unknown direction")
	}
	if strings.TrimSpace(token.ProjectID) == "" || strings.TrimSpace(token.ID) == "" {
		return pageToken{}, invalidPageToken("missing project or boundary id")
	}
	if token.Status != nil && !token.Status.Valid() {
		return pageToken{}, invalidPageToken("unknown status")
	}
	if token.Limit <= 0 {
		return pageToken{}, invalidPageToken("non-positive limit")
	}
	if _, err := time.Parse(time.RFC3339Nano, token.UpdatedAt); err != nil {
		return pageToken{}, invalidPageToken("invalid boundary timestamp")
	}
	return token, nil
}

func invalidPageToken(message string) error {
	return fmt.Errorf("%w: %s", ErrInvalidPageToken, message)
}
