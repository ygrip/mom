package agentskill

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// State is the per-harness outcome of an install or uninstall.
type State string

const (
	StateNotDetected       State = "not detected"
	StateConfigured        State = "configured"
	StateAlreadyConfigured State = "already configured"
	StateConflict          State = "conflict"
	StateWarning           State = "warning"
	StateRemoved           State = "removed"
	StateNotInstalled      State = "not installed"
)

// Result describes one harness.
type Result struct {
	Harness string
	State   State
	Detail  string
}

// Runner locates harness executables; tests substitute a fake.
type Runner interface {
	LookPath(file string) (string, error)
}

type execRunner struct{}

func (execRunner) LookPath(file string) (string, error) { return exec.LookPath(file) }

type provider struct{ name, executable, directory string }

// providers lists harnesses in report order. Pi and Codex share one directory.
func providers(home string) []provider {
	shared := filepath.Join(home, ".agents", "skills", "mom")
	return []provider{
		{name: "codex", executable: "codex", directory: shared},
		{name: "claude", executable: "claude", directory: filepath.Join(home, ".claude", "skills", "mom")},
		{name: "pi", executable: "pi", directory: shared},
	}
}

// Install writes the bundle for every detected harness using the real PATH and home.
func Install() []Result {
	home, err := os.UserHomeDir()
	if err != nil {
		return homeError(err)
	}
	return InstallWithHome(execRunner{}, home)
}

// InstallWithHome writes the bundle for each harness found by runner.
func InstallWithHome(runner Runner, home string) []Result {
	results := []Result{}
	// Pi and Codex discover the same directory: process it once, but still
	// report each detected harness.
	byDirectory := map[string]Result{}
	for _, p := range providers(home) {
		if _, err := runner.LookPath(p.executable); err != nil {
			results = append(results, Result{Harness: p.name, State: StateNotDetected})
			continue
		}
		result, ok := byDirectory[p.directory]
		if !ok {
			result = installProvider(p)
			byDirectory[p.directory] = result
		}
		result.Harness = p.name
		results = append(results, result)
	}
	return results
}

// Uninstall removes managed bundle files for every harness location.
func Uninstall() []Result {
	home, err := os.UserHomeDir()
	if err != nil {
		return homeError(err)
	}
	return UninstallWithHome(home)
}

// UninstallWithHome removes managed files regardless of executable detection.
func UninstallWithHome(home string) []Result {
	results := []Result{}
	byDirectory := map[string]Result{}
	for _, p := range providers(home) {
		result, ok := byDirectory[p.directory]
		if !ok {
			result = uninstallProvider(p)
			byDirectory[p.directory] = result
		}
		result.Harness = p.name
		results = append(results, result)
	}
	return results
}

func homeError(err error) []Result {
	detail := "resolve home directory: " + err.Error()
	return []Result{
		{Harness: "codex", State: StateWarning, Detail: detail},
		{Harness: "claude", State: StateWarning, Detail: detail},
		{Harness: "pi", State: StateWarning, Detail: detail},
	}
}

func sortedPaths(files map[string]string) []string {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// safePath resolves relative inside directory, refusing symlinks and
// non-regular files anywhere under the harness root (<home>/.agents or .claude).
func safePath(directory, relative string) (string, error) {
	if relative == "" || filepath.IsAbs(relative) || strings.Contains(relative, "\\") {
		return "", fmt.Errorf("invalid skill path")
	}
	clean := filepath.Clean(filepath.FromSlash(relative))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) || clean == "." {
		return "", fmt.Errorf("invalid skill path")
	}
	base := filepath.Dir(filepath.Dir(directory))
	path := filepath.Join(directory, clean)
	rel, err := filepath.Rel(base, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("invalid skill path")
	}
	current := base
	for _, part := range append([]string{""}, strings.Split(rel, string(os.PathSeparator))...) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%s is a symlink; left unchanged", current)
		}
		if current != path && !info.IsDir() {
			return "", fmt.Errorf("%s is not a directory", current)
		}
		if current == path && !info.Mode().IsRegular() {
			return "", fmt.Errorf("%s is not a regular file", current)
		}
	}
	return path, nil
}

func conflict(detail string) Result { return Result{State: StateConflict, Detail: detail} }

func installProvider(p provider) Result {
	files := Files()
	type change struct{ path, content string }
	var changes []change
	// Preflight the whole bundle before any write so a late collision cannot
	// leave a refreshed root beside user-owned references.
	for _, relative := range sortedPaths(files) {
		path, err := safePath(p.directory, relative)
		if err != nil {
			return conflict(err.Error())
		}
		existing, err := os.ReadFile(path)
		switch {
		case err == nil && string(existing) == files[relative]:
			continue
		case err == nil && !IsManaged(string(existing)):
			return conflict(fmt.Sprintf("%s is not managed by Mom; bundle left unchanged", path))
		case err != nil && !os.IsNotExist(err):
			return Result{State: StateWarning, Detail: err.Error()}
		}
		changes = append(changes, change{path, files[relative]})
	}
	if len(changes) == 0 {
		return Result{State: StateAlreadyConfigured, Detail: p.directory}
	}
	for _, file := range changes {
		if err := atomicWrite(file.path, []byte(file.content), 0o644); err != nil {
			return Result{State: StateWarning, Detail: err.Error()}
		}
	}
	return Result{State: StateConfigured, Detail: p.directory}
}

func uninstallProvider(p provider) Result {
	var paths []string
	for _, relative := range sortedPaths(Files()) {
		path, err := safePath(p.directory, relative)
		if err != nil {
			return conflict(err.Error())
		}
		existing, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return Result{State: StateWarning, Detail: err.Error()}
		}
		if !IsManaged(string(existing)) {
			return conflict(fmt.Sprintf("%s is not managed by Mom; bundle left unchanged", path))
		}
		paths = append(paths, path)
	}
	if len(paths) == 0 {
		return Result{State: StateNotInstalled}
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return Result{State: StateWarning, Detail: err.Error()}
		}
	}
	// Empty bundle directories are removed non-recursively; user-added files keep them.
	for _, directory := range []string{filepath.Join(p.directory, "references"), p.directory} {
		_ = os.Remove(directory)
	}
	return Result{State: StateRemoved, Detail: p.directory}
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular file %s", path)
		}
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".mom-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if err = file.Chmod(mode); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(name, path)
}
