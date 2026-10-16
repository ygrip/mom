package daemon

import (
	"bytes"
	"context"
	"testing"
	"time"

	"mom/internal/gc"
	"mom/internal/memory"
)

func TestRunPeriodicGC_RunsOnTick(t *testing.T) {
	sqlDB := newTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	now := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)

	memStore := memory.NewStore(sqlDB)
	stale := &memory.Memory{
		ID:        "D-stale",
		Type:      memory.TypeLearning,
		Status:    memory.StatusCandidate,
		Title:     "test memory D-stale",
		Summary:   "seeded for gc_schedule_test.go",
		CreatedAt: now.AddDate(0, 0, -2),
		UpdatedAt: now.AddDate(0, 0, -2),
	}
	if err := memStore.Create(ctx, stale); err != nil {
		t.Fatalf("create stale candidate: %v", err)
	}

	tickC := make(chan time.Time, 1)
	var out bytes.Buffer
	go runPeriodicGC(ctx, sqlDB, gc.Options{
		EventsDays:          30,
		FailedEventsDays:    90,
		CandidateExpiryDays: 1,
	}, tickC, &out)

	tickC <- now

	deadline := time.After(2 * time.Second)
	for {
		got, err := memStore.Get(ctx, "D-stale")
		if err != nil {
			t.Fatalf("Get(D-stale): %v", err)
		}
		if got.Status == memory.StatusInvalidated {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("stale candidate status = %q after timeout, want invalidated", got.Status)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestRunPeriodicGC_StopsOnContextCancel(t *testing.T) {
	sqlDB := newTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())

	tickC := make(chan time.Time)
	var out bytes.Buffer
	done := make(chan struct{})
	go func() {
		runPeriodicGC(ctx, sqlDB, gc.Options{
			EventsDays:          30,
			FailedEventsDays:    90,
			CandidateExpiryDays: 30,
		}, tickC, &out)
		close(done)
	}()

	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runPeriodicGC did not return promptly after context cancel")
	}
}
