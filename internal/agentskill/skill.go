// Package agentskill owns the lazy agent-skill bundle installed for each
// supported coding harness.
package agentskill

import (
	"embed"
	"io/fs"
	"strings"
)

// ManagedMarker anchors ownership of every installed bundle file.
const ManagedMarker = "Managed by Mom. Re-run `mom skill install` to refresh."

//go:embed content/SKILL.md content/references/*.md
var content embed.FS

// Render returns the small routing skill, not its lazy references.
func Render() string {
	return readContent("content/SKILL.md")
}

// Files returns an independently owned map of portable relative bundle paths.
func Files() map[string]string {
	files := make(map[string]string)
	err := fs.WalkDir(content, "content", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			files[strings.TrimPrefix(path, "content/")] = readContent(path)
		}
		return nil
	})
	if err != nil {
		panic("agentskill: embedded bundle: " + err.Error())
	}
	return files
}

func readContent(path string) string {
	value, err := content.ReadFile(path)
	if err != nil {
		panic("agentskill: embedded content: " + err.Error())
	}
	return string(value)
}

// IsManaged reports whether value is a Mom-owned bundle file: either a
// reference starting with the marker, or a root skill whose body starts with it.
func IsManaged(value string) bool {
	marker := "<!-- " + ManagedMarker + " -->\n"
	if strings.HasPrefix(value, marker) {
		return true
	}
	if !strings.HasPrefix(value, "---\nname: mom\n") {
		return false
	}
	_, body, ok := strings.Cut(value[len("---\n"):], "\n---\n")
	return ok && strings.HasPrefix(body, "\n"+marker)
}
