package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mom/internal/agentskill"
)

// skillRunner is a fake agentskill.Runner: only the listed executables are
// "on PATH".
type skillRunner []string

func (r skillRunner) LookPath(file string) (string, error) {
	for _, name := range r {
		if name == file {
			return "/fake/" + file, nil
		}
	}
	return "", errors.New("not found")
}

func useSkillRunner(t *testing.T, home string, detected ...string) {
	t.Helper()
	installSkillFunc = func() []agentskill.Result { return agentskill.InstallWithHome(skillRunner(detected), home) }
}

func runRoot(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := newRootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(new(testWriter))
	err := cmd.Execute()
	return out.String(), err
}

func TestSkillInstallAndUninstallCommands(t *testing.T) {
	home := setupInstallEnv(t)
	useSkillRunner(t, home, "pi", "claude")

	out, err := runRoot(t, "skill", "install")
	if err != nil {
		t.Fatalf("skill install: %v\n%s", err, out)
	}
	for _, want := range []string{"codex skill: not detected", "claude skill: configured", "pi skill: configured"} {
		if !strings.Contains(out, want) {
			t.Errorf("install output missing %q:\n%s", want, out)
		}
	}
	for _, p := range []string{
		".agents/skills/mom/SKILL.md",
		".agents/skills/mom/references/recall.md",
		".claude/skills/mom/SKILL.md",
		".claude/skills/mom/references/workstreams.md",
	} {
		if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(p))); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}

	out, err = runRoot(t, "skill", "install")
	if err != nil || !strings.Contains(out, "claude skill: already configured") {
		t.Fatalf("re-run: err=%v\n%s", err, out)
	}

	out, err = runRoot(t, "skill", "uninstall")
	if err != nil || !strings.Contains(out, "claude skill: removed") {
		t.Fatalf("uninstall: err=%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "mom")); !os.IsNotExist(err) {
		t.Errorf("skill dir still present: %v", err)
	}
}

func TestSkillInstallConflictFailsCommand(t *testing.T) {
	home := setupInstallEnv(t)
	useSkillRunner(t, home, "claude")
	target := filepath.Join(home, ".claude", "skills", "mom", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runRoot(t, "skill", "install")
	if err == nil || !strings.Contains(out, "claude skill: conflict") {
		t.Fatalf("want conflict failure, err=%v\n%s", err, out)
	}
	if data, _ := os.ReadFile(target); string(data) != "mine\n" {
		t.Fatalf("user file overwritten: %q", data)
	}
}

func TestInstallAndUninstallManageSkill(t *testing.T) {
	home := setupInstallEnv(t)
	useSkillRunner(t, home, "pi", "claude")

	out, err := runRoot(t, "install")
	if err != nil {
		t.Fatalf("mom install: %v\n%s", err, out)
	}
	for _, want := range []string{"Claude skill   ✓", "Codex skill    - (not detected)", "Pi skill       ✓"} {
		if !strings.Contains(out, want) {
			t.Errorf("install report missing %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "mom", "SKILL.md")); err != nil {
		t.Fatalf("install did not write skill: %v", err)
	}

	out, err = runRoot(t, "uninstall")
	if err != nil {
		t.Fatalf("mom uninstall: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Claude skill  ✓ removed") {
		t.Errorf("uninstall report missing skill removal:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "mom", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("uninstall left skill behind: %v", err)
	}
}

func TestInstallSkillConflictDoesNotFailInstall(t *testing.T) {
	home := setupInstallEnv(t)
	useSkillRunner(t, home, "pi")
	target := filepath.Join(home, ".agents", "skills", "mom", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runRoot(t, "install")
	if err != nil {
		t.Fatalf("install must survive a skill conflict: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Pi skill       ! conflict") || !strings.Contains(out, "Mom installed.") {
		t.Errorf("unexpected report:\n%s", out)
	}
}
