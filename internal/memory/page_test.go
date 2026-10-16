package memory

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestBrowse_KeysetPaginationAndFilters(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	const projectID = "github.com/ygrip/mom"
	statuses := []Status{StatusCandidate, StatusVerified, StatusActive, StatusSuperseded, StatusDeprecated, StatusInvalidated, StatusDisputed}
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i := 1; i <= 12; i++ {
		m := fullMemory(fmt.Sprintf("M%02d", i))
		m.ProjectID.String = projectID
		m.Status = statuses[(i-1)%len(statuses)]
		m.UpdatedAt = base.Add(time.Duration(i) * time.Minute)
		m.CreatedAt = m.UpdatedAt
		if i == 9 {
			m.UpdatedAt = base.Add(10 * time.Minute)
		}
		if err := store.Create(ctx, m); err != nil {
			t.Fatalf("Create(%s): %v", m.ID, err)
		}
	}
	other := fullMemory("OTHER")
	other.ProjectID.String = "github.com/ygrip/other"
	other.UpdatedAt = base.Add(100 * time.Minute)
	other.CreatedAt = other.UpdatedAt
	if err := store.Create(ctx, other); err != nil {
		t.Fatalf("Create(other): %v", err)
	}

	first, err := store.Browse(ctx, BrowseRequest{ProjectID: projectID, Limit: 5})
	if err != nil {
		t.Fatalf("Browse(first): %v", err)
	}
	assertBrowseIDs(t, first, "M12", "M11", "M10", "M09", "M08")
	if first.NextPage == "" || first.PreviousPage != "" {
		t.Fatalf("first tokens = next=%q previous=%q", first.NextPage, first.PreviousPage)
	}

	second, err := store.Browse(ctx, BrowseRequest{PageToken: first.NextPage})
	if err != nil {
		t.Fatalf("Browse(second): %v", err)
	}
	assertBrowseIDs(t, second, "M07", "M06", "M05", "M04", "M03")
	if second.NextPage == "" || second.PreviousPage == "" {
		t.Fatalf("second tokens = next=%q previous=%q", second.NextPage, second.PreviousPage)
	}

	third, err := store.Browse(ctx, BrowseRequest{PageToken: second.NextPage})
	if err != nil {
		t.Fatalf("Browse(third): %v", err)
	}
	assertBrowseIDs(t, third, "M02", "M01")
	if third.NextPage != "" || third.PreviousPage == "" {
		t.Fatalf("third tokens = next=%q previous=%q", third.NextPage, third.PreviousPage)
	}

	backSecond, err := store.Browse(ctx, BrowseRequest{PageToken: third.PreviousPage})
	if err != nil {
		t.Fatalf("Browse(back second): %v", err)
	}
	assertBrowseIDs(t, backSecond, "M07", "M06", "M05", "M04", "M03")
	backFirst, err := store.Browse(ctx, BrowseRequest{PageToken: backSecond.PreviousPage})
	if err != nil {
		t.Fatalf("Browse(back first): %v", err)
	}
	assertBrowseIDs(t, backFirst, "M12", "M11", "M10", "M09", "M08")

	for _, status := range statuses {
		page, err := store.Browse(ctx, BrowseRequest{ProjectID: projectID, Status: &status, Limit: 20})
		if err != nil {
			t.Fatalf("Browse(%s): %v", status, err)
		}
		for _, item := range page.Items {
			if item.Status != status {
				t.Errorf("status %s returned %s", status, item.Status)
			}
		}
	}

	empty, err := store.Browse(ctx, BrowseRequest{ProjectID: "github.com/ygrip/empty", Limit: 5})
	if err != nil || len(empty.Items) != 0 || empty.NextPage != "" || empty.PreviousPage != "" {
		t.Errorf("empty Browse = %+v, %v", empty, err)
	}
}

func TestBrowse_RejectsInvalidTokensAndStateMixing(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	for _, token := range []string{"%%%", mustPageToken(t, pageToken{Version: 2, Direction: pageDirectionForward, ProjectID: "github.com/ygrip/mom", Limit: 1, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano), ID: "M1"})} {
		_, err := store.Browse(ctx, BrowseRequest{PageToken: token})
		if !errors.Is(err, ErrInvalidPageToken) {
			t.Errorf("Browse(%q) error = %v, want ErrInvalidPageToken", token, err)
		}
	}
	status := StatusActive
	_, err := store.Browse(ctx, BrowseRequest{PageToken: "%%%", Status: &status})
	if !errors.Is(err, ErrInvalidPageToken) {
		t.Errorf("mixed state error = %v, want ErrInvalidPageToken", err)
	}
}

func assertBrowseIDs(t *testing.T, page BrowsePage, want ...string) {
	t.Helper()
	if len(page.Items) != len(want) {
		t.Fatalf("items = %+v, want %v", page.Items, want)
	}
	for i, item := range page.Items {
		if item.ID != want[i] {
			t.Errorf("item %d = %q, want %q", i, item.ID, want[i])
		}
	}
}

func mustPageToken(t *testing.T, token pageToken) string {
	t.Helper()
	encoded, err := encodePageToken(token)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
