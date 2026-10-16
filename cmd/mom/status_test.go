// status_test.go covers mom-6cz.4 ("mom status"): it runs with no daemon,
// its overview reflects real DB state, its metrics report "not yet
// recorded" until something actually observes them, and structured
// logging stays off by default.
package main

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"mom/internal/memory"
)

func TestStatus_RunsWithNoDaemon(t *testing.T) {
	setupInstallEnv(t) // isolated HOME/XDG, no daemon ever started

	cmd := newRootCmd()
	cmd.SetArgs([]string{"status"})
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mom status with no daemon running: %v", err)
	}

	report := out.String()
	if !strings.Contains(report, "daemon running: false") {
		t.Errorf("expected 'daemon running: false', got:\n%s", report)
	}
}

func TestStatus_OverviewReflectsRealDBState(t *testing.T) {
	setupInstallEnv(t)

	sqlDB, err := openDB()
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	store := memory.NewStore(sqlDB)
	for i := 0; i < 3; i++ {
		m := &memory.Memory{
			ID:         fmt.Sprintf("seed-%d", i),
			ProjectID:  sql.NullString{String: "github.com/acme/proj", Valid: true},
			Type:       memory.TypeConvention,
			Title:      "seeded",
			Summary:    "seeded memory",
			Status:     memory.StatusCandidate,
			Importance: sql.NullString{String: string(memory.ImportanceMedium), Valid: true},
		}
		if err := store.Create(t.Context(), m); err != nil {
			t.Fatalf("seed candidate %d: %v", i, err)
		}
	}
	sqlDB.Close()

	cmd := newRootCmd()
	cmd.SetArgs([]string{"status"})
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mom status: %v", err)
	}

	report := out.String()
	if !strings.Contains(report, "memories (candidate): 3") {
		t.Errorf("expected 3 seeded candidates reflected in status, got:\n%s", report)
	}
}

func TestStatus_MetricsNotYetRecordedByDefault(t *testing.T) {
	setupInstallEnv(t)

	cmd := newRootCmd()
	cmd.SetArgs([]string{"status"})
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mom status: %v", err)
	}

	report := out.String()
	for _, want := range []string{
		"retrieval latency: not yet recorded",
		"memory results returned (total, all context requests): not yet recorded",
		"zero-result rate: not yet recorded",
		"candidate→verified/active promotions (total): not yet recorded",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("expected %q in fresh-install status output, got:\n%s", want, report)
		}
	}
}

func TestStatus_LoggingDisabledByDefault(t *testing.T) {
	setupInstallEnv(t)

	cmd := newRootCmd()
	cmd.SetArgs([]string{"status"})
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mom status: %v", err)
	}

	if !strings.Contains(out.String(), "Structured logs: disabled") {
		t.Errorf("expected logging to be reported disabled by default, got:\n%s", out.String())
	}
}
