// skill.go implements "mom skill install|uninstall" and the helpers
// install.go/uninstall.go use to fold the same bundle into "mom install" and
// "mom uninstall". The bundle itself (a small routing SKILL.md plus lazy
// references) is embedded in internal/agentskill; it is written under
// ~/.agents/skills/mom (Pi and Codex) and ~/.claude/skills/mom (Claude Code)
// for each harness whose executable is on PATH.
package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"mom/internal/agentskill"
)

// Overridable in tests so install/uninstall can be exercised without
// depending on which harness executables the test machine has on PATH.
var (
	installSkillFunc   = agentskill.Install
	uninstallSkillFunc = agentskill.Uninstall
)

func newSkillCmd() *cobra.Command {
	skill := &cobra.Command{
		Use:   "skill",
		Short: "Install or remove mom's agent skill for Claude Code, Codex, and Pi",
	}
	skill.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "Write mom's lazy agent skill for each detected harness",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return printSkillResults(cmd.OutOrStdout(), installSkillFunc())
		},
	})
	skill.AddCommand(&cobra.Command{
		Use:   "uninstall",
		Short: "Remove the mom-managed agent skill files",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return printSkillResults(cmd.OutOrStdout(), uninstallSkillFunc())
		},
	})
	return skill
}

// printSkillResults prints one line per harness and fails when any harness
// reported a conflict or warning, after all lines are printed.
func printSkillResults(out io.Writer, results []agentskill.Result) error {
	failed := 0
	for _, r := range results {
		line := fmt.Sprintf("%s skill: %s", r.Harness, r.State)
		if r.Detail != "" {
			line += " (" + r.Detail + ")"
		}
		fmt.Fprintln(out, line)
		if skillNeedsAttention(r) {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("skill: %d harness(es) need attention", failed)
	}
	return nil
}

func skillNeedsAttention(r agentskill.Result) bool {
	return r.State == agentskill.StateConflict || r.State == agentskill.StateWarning
}

// printSkillReport writes install's per-harness skill rows in the same
// "label   status" column style as the hook rows. A conflict or warning is
// reported but never fails the install: the skill is an add-on to hooks+MCP.
func printSkillReport(out io.Writer, results []agentskill.Result) {
	for _, r := range results {
		label := fmt.Sprintf("%-14s", skillLabel(r.Harness))
		switch {
		case skillNeedsAttention(r):
			fmt.Fprintf(out, "%s ! %s (%s)\n", label, r.State, r.Detail)
		case r.State == agentskill.StateNotDetected:
			fmt.Fprintf(out, "%s - (not detected)\n", label)
		case r.State == agentskill.StateAlreadyConfigured:
			fmt.Fprintf(out, "%s ✓ (already configured)\n", label)
		default:
			fmt.Fprintf(out, "%s ✓\n", label)
		}
	}
}

// printSkillRemoval is uninstall's counterpart of printSkillReport.
func printSkillRemoval(out io.Writer, results []agentskill.Result) {
	for _, r := range results {
		label := fmt.Sprintf("%-13s", skillLabel(r.Harness))
		switch {
		case skillNeedsAttention(r):
			fmt.Fprintf(out, "%s ! %s (%s)\n", label, r.State, r.Detail)
		case r.State == agentskill.StateRemoved:
			fmt.Fprintf(out, "%s ✓ removed\n", label)
		default:
			fmt.Fprintf(out, "%s - (not found)\n", label)
		}
	}
}

func skillLabel(harness string) string {
	switch harness {
	case "claude":
		return "Claude skill"
	case "codex":
		return "Codex skill"
	case "pi":
		return "Pi skill"
	default:
		return harness + " skill"
	}
}
