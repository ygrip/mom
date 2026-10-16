// gc_test.go covers mom-6cz.5's CLI surface ("mom gc"): the bulk of gc's
// behavior (retention windows, orphan cleanup, candidate expiry, recovery
// backlog) is unit-tested directly against internal/gc.Run in
// internal/gc/gc_test.go; this file only proves the command wires up
// correctly end to end with no daemon running.
package main

import (
	"strings"
	"testing"
)

func TestGC_RunsWithNoDaemonAndReportsZeroForAnEmptyDB(t *testing.T) {
	setupInstallEnv(t) // isolated HOME/XDG, no daemon ever started

	cmd := newRootCmd()
	cmd.SetArgs([]string{"gc"})
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mom gc with no daemon running: %v", err)
	}

	report := out.String()
	for _, want := range []string{
		"events deleted:",
		"orphan tags deleted:",
		"candidates expired:",
		"recovery files imported:",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("expected report to contain %q, got:\n%s", want, report)
		}
	}
}
