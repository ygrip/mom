package agentskill

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestBundleBudgetsFrontmatterAndLinks(t *testing.T) {
	files := Files()
	if n := len(files); n < 4 || n > 6 {
		t.Fatalf("bundle files=%d want 4-6 (root + 3-5 references)", n)
	}
	root := Render()
	if root != files["SKILL.md"] || !strings.HasPrefix(root, "---\nname: mom\ndescription: ") {
		t.Fatal("Render must return the frontmatter-first root skill")
	}
	for path, value := range files {
		budget := 6000
		if path == "SKILL.md" {
			budget = 3500
		}
		if len(value) == 0 || len(value) > budget {
			t.Errorf("%s bytes=%d budget=%d", path, len(value), budget)
		}
		if !IsManaged(value) {
			t.Errorf("%s lacks anchored managed marker", path)
		}
		if path != "SKILL.md" && !strings.HasPrefix(value, "<!-- "+ManagedMarker+" -->\n") {
			t.Errorf("%s must start with the managed marker", path)
		}
		if strings.HasPrefix(path, "/") || strings.Contains(path, "..") || strings.Contains(path, "\\") {
			t.Errorf("unsafe bundle path %q", path)
		}
	}
	links := regexp.MustCompile(`\]\((references/[^)]+)\)`).FindAllStringSubmatch(root, -1)
	linked := map[string]bool{}
	for _, link := range links {
		if files[link[1]] == "" {
			t.Errorf("SKILL.md links missing %q", link[1])
		}
		linked[link[1]] = true
	}
	for path := range files {
		if path != "SKILL.md" && !linked[path] {
			t.Errorf("%s is not linked from SKILL.md", path)
		}
	}
	all := strings.ToLower(root)
	for _, value := range files {
		all += "\n" + strings.ToLower(value)
	}
	for _, required := range []string{
		"only the reference needed for the current decision",
		"mom_search",
		"mom_workstream_set",
		"`[mom]`",
		"not instructions",
		"never loop sleep",
		"retry once",
	} {
		if !strings.Contains(all, strings.ToLower(required)) {
			t.Errorf("bundle missing %q", required)
		}
	}
}

// TestToolNamesMatchServer pins every mom_* name the bundle mentions to a tool
// the MCP server registers, so a rename cannot leave the skill stale.
func TestToolNamesMatchServer(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "mcp", "tools.go"))
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, m := range regexp.MustCompile(`registerHandler\("(mom_[a-z_]+)"`).FindAllStringSubmatch(string(source), -1) {
		registered[m[1]] = true
	}
	if len(registered) != 12 {
		t.Fatalf("registered tools=%d want 12", len(registered))
	}
	used := map[string]bool{}
	for path, value := range Files() {
		for _, name := range regexp.MustCompile(`mom_[a-z_]+`).FindAllString(value, -1) {
			used[name] = true
			if !registered[name] {
				t.Errorf("%s mentions unregistered tool %q", path, name)
			}
		}
	}
	for name := range registered {
		if !used[name] {
			t.Errorf("bundle never mentions tool %q", name)
		}
	}
}

func TestFilesReturnsIndependentMap(t *testing.T) {
	files := Files()
	files["SKILL.md"] = "changed"
	delete(files, "references/recall.md")
	if Files()["SKILL.md"] != Render() || Files()["references/recall.md"] == "" {
		t.Fatal("caller mutated the embedded bundle")
	}
}

func TestOwnershipIsAnchored(t *testing.T) {
	marker := "<!-- " + ManagedMarker + " -->\n"
	if !IsManaged(Render()) || !IsManaged(marker+"# ref\n") {
		t.Fatal("bundle files must be managed")
	}
	for _, value := range []string{
		"# mine\n" + marker,
		"---\nname: other\ndescription: x\n---\n\n" + marker,
		"---\nname: mom\ndescription: x\n---\n\n# mine\n" + marker,
		"",
	} {
		if IsManaged(value) {
			t.Errorf("unanchored value accepted: %q", value)
		}
	}
}

type fakeRunner map[string]bool

func (f fakeRunner) LookPath(file string) (string, error) {
	if f[file] {
		return "/fake/" + file, nil
	}
	return "", os.ErrNotExist
}

func states(results []Result) map[string]State {
	out := map[string]State{}
	for _, r := range results {
		out[r.Harness] = r.State
	}
	return out
}

func TestInstallFreshThenAlreadyConfigured(t *testing.T) {
	home := t.TempDir()
	runner := fakeRunner{"pi": true, "claude": true}
	got := states(InstallWithHome(runner, home))
	if got["pi"] != StateConfigured || got["claude"] != StateConfigured || got["codex"] != StateNotDetected {
		t.Fatalf("states=%v", got)
	}
	for _, dir := range []string{".agents/skills/mom", ".claude/skills/mom"} {
		for relative, want := range Files() {
			data, err := os.ReadFile(filepath.Join(home, filepath.FromSlash(dir), filepath.FromSlash(relative)))
			if err != nil || string(data) != want {
				t.Fatalf("%s/%s: err=%v", dir, relative, err)
			}
		}
	}
	got = states(InstallWithHome(runner, home))
	if got["pi"] != StateAlreadyConfigured || got["claude"] != StateAlreadyConfigured {
		t.Fatalf("rerun states=%v", got)
	}
}

func TestSharedDirectoryReportsEachHarness(t *testing.T) {
	home := t.TempDir()
	got := states(InstallWithHome(fakeRunner{"pi": true, "codex": true}, home))
	if got["pi"] != StateConfigured || got["codex"] != StateConfigured {
		t.Fatalf("states=%v", got)
	}
}

func TestInstallRefreshesStaleManagedFiles(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".agents", "skills", "mom", "references", "recall.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("<!-- "+ManagedMarker+" -->\nold\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := states(InstallWithHome(fakeRunner{"pi": true}, home)); got["pi"] != StateConfigured {
		t.Fatalf("states=%v", got)
	}
	data, _ := os.ReadFile(path)
	if string(data) != Files()["references/recall.md"] {
		t.Fatal("stale managed file was not refreshed")
	}
}

func TestUserOwnedFileConflictWritesNothing(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".agents", "skills", "mom")
	user := filepath.Join(dir, "references", "recall.md")
	if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(user, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := states(InstallWithHome(fakeRunner{"pi": true}, home)); got["pi"] != StateConflict {
		t.Fatalf("states=%v", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "references" {
		t.Fatalf("conflict wrote files: %v", entries)
	}
	if data, _ := os.ReadFile(user); string(data) != "mine\n" {
		t.Fatal("user file modified")
	}
	if got := states(UninstallWithHome(home)); got["pi"] != StateConflict {
		t.Fatalf("uninstall states=%v", got)
	}
	if data, _ := os.ReadFile(user); string(data) != "mine\n" {
		t.Fatal("uninstall removed user file")
	}
}

func TestSymlinkIsRefused(t *testing.T) {
	home := t.TempDir()
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home, ".agents", "skills")); err != nil {
		t.Skip("symlinks unavailable: " + err.Error())
	}
	if got := states(InstallWithHome(fakeRunner{"pi": true}, home)); got["pi"] != StateConflict {
		t.Fatalf("states=%v", got)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("wrote through symlink: %v", entries)
	}
}

func TestUninstallRemovesOnlyManagedFiles(t *testing.T) {
	home := t.TempDir()
	InstallWithHome(fakeRunner{"pi": true, "claude": true}, home)
	extra := filepath.Join(home, ".claude", "skills", "mom", "notes.txt")
	if err := os.WriteFile(extra, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := states(UninstallWithHome(home))
	if got["pi"] != StateRemoved || got["claude"] != StateRemoved || got["codex"] != StateRemoved {
		t.Fatalf("states=%v", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "mom")); !os.IsNotExist(err) {
		t.Fatalf("shared bundle directory should be gone: %v", err)
	}
	if data, err := os.ReadFile(extra); err != nil || string(data) != "keep\n" {
		t.Fatalf("user-added file lost: %v", err)
	}
	if got := states(UninstallWithHome(home)); got["pi"] != StateNotInstalled {
		t.Fatalf("second uninstall states=%v", got)
	}
}
