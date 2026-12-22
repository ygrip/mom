// memory.go wires the direct memory CRUD/lifecycle commands (mom-bbw.14):
// "mom get", "mom remember", "mom history", and "mom supersede", all
// thin Cobra wrappers over internal/memory.Store.
package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"mom/internal/memory"
	"mom/internal/project"
)

// newGetCmd builds "mom get <id>".
func newGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get a single memory by id",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			store := memory.NewStore(sqlDB)
			m, err := store.Get(ctx, args[0])
			if err != nil {
				return fmt.Errorf("get %q: %w", args[0], err)
			}

			printMemory(cmd.OutOrStdout(), m)
			return nil
		},
	}
}

// newHistoryCmd builds "mom history <id>": the full supersession chain
// containing id, printed oldest-to-newest (Store.History's own order).
func newHistoryCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "history <id>",
		Short: "Show memory history",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			store := memory.NewStore(sqlDB)
			chain, err := store.History(ctx, args[0])
			if err != nil {
				return fmt.Errorf("history %q: %w", args[0], err)
			}

			out := cmd.OutOrStdout()
			for i, m := range chain {
				fmt.Fprintf(out, "%d. %s  [%s]  %s\n", i+1, m.ID, m.Status, m.Title)
			}
			return nil
		},
	}
}

// rememberFlags holds the fields a caller can set when creating a memory,
// shared between "mom remember" (a brand-new memory) and "mom supersede"
// (the replacement memory in a supersession).
type rememberFlags struct {
	id         string
	typ        string
	status     string
	title      string
	summary    string
	body       string
	project    string
	component  string
	workstream string
	importance string
	confidence string
	tags       string
	evidence   string
	dir        string
}

// registerRememberFlags attaches the flags rememberFlags reads from to cmd.
// requireCore controls whether --type/--title/--summary are marked required
// (both remember and supersede need them; supersede additionally requires
// the old-id positional argument, handled by its own command).
func registerRememberFlags(cmd *cobra.Command, f *rememberFlags) {
	cmd.Flags().StringVar(&f.id, "id", "", "memory id (auto-generated from --type if omitted)")
	cmd.Flags().StringVar(&f.typ, "type", "", "memory type: decision, constraint, learning, anti-pattern, convention, rejected-approach")
	cmd.Flags().StringVar(&f.status, "status", string(memory.StatusCandidate), "initial lifecycle status")
	cmd.Flags().StringVar(&f.title, "title", "", "short title")
	cmd.Flags().StringVar(&f.summary, "summary", "", "one-line summary")
	cmd.Flags().StringVar(&f.body, "body", "", "full body text")
	cmd.Flags().StringVar(&f.project, "project", "", "project scope (defaults to the current project)")
	cmd.Flags().StringVar(&f.component, "component", "", "component scope")
	cmd.Flags().StringVar(&f.workstream, "workstream", "", "workstream scope")
	cmd.Flags().StringVar(&f.importance, "importance", "", "importance: low, medium, high, critical")
	cmd.Flags().StringVar(&f.confidence, "confidence", "", "free-text confidence label")
	cmd.Flags().StringVar(&f.tags, "tags", "", "comma-separated tags")
	cmd.Flags().StringVar(&f.evidence, "evidence", "", "comma-separated evidence entries")
	cmd.Flags().StringVar(&f.dir, "dir", "", "run as if invoked from this directory instead of the current working directory")

	_ = cmd.MarkFlagRequired("type")
	_ = cmd.MarkFlagRequired("title")
	_ = cmd.MarkFlagRequired("summary")
}

// buildMemory validates f and constructs the Memory it describes. project
// is the fallback project scope used when f.project is empty (the caller's
// detected current project); organization is derived from that same
// fallback so a memory created against the current project is also
// attributed to its organization.
func buildMemory(f *rememberFlags, fallbackProject, fallbackOrganization string) (*memory.Memory, error) {
	typ := memory.MemoryType(strings.ToLower(strings.TrimSpace(f.typ)))
	if !typ.Creatable() {
		return nil, fmt.Errorf("invalid --type %q", f.typ)
	}
	status := memory.Status(strings.ToLower(strings.TrimSpace(f.status)))
	if !status.Valid() {
		return nil, fmt.Errorf("invalid --status %q", f.status)
	}

	id := f.id
	if id == "" {
		var err error
		id, err = generateMemoryID(typ)
		if err != nil {
			return nil, err
		}
	}

	projectID := f.project
	organization := ""
	if projectID == "" {
		projectID = fallbackProject
		organization = fallbackOrganization
	}

	m := &memory.Memory{
		ID:           id,
		Type:         typ,
		Status:       status,
		ProjectID:    nullString(projectID),
		Organization: nullString(organization),
		Component:    nullString(f.component),
		WorkstreamID: nullString(f.workstream),
		Title:        f.title,
		Summary:      f.summary,
		Body:         nullString(f.body),
		Confidence:   nullString(f.confidence),
		Importance:   nullString(strings.ToLower(strings.TrimSpace(f.importance))),
		Tags:         splitCSV(f.tags),
		Evidence:     splitCSV(f.evidence),
	}
	return m, nil
}

// newRememberCmd builds "mom remember": records a brand-new memory. Per the
// lifecycle rules (§9), a freshly remembered thing defaults to "candidate"
// unless the caller explicitly passes --status.
func newRememberCmd() *cobra.Command {
	var f rememberFlags

	cmd := &cobra.Command{
		Use:   "remember",
		Short: "Record a new memory",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			fallbackProject := ""
			if f.project == "" {
				fallbackProject, err = currentProjectKey(ctx, sqlDB, f.dir)
				if err != nil {
					return err
				}
			}

			m, err := buildMemory(&f, fallbackProject, organizationOf(fallbackProject))
			if err != nil {
				return err
			}

			store := memory.NewStore(sqlDB)
			if err := store.Create(ctx, m); err != nil {
				return fmt.Errorf("remember: %w", err)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "%s\n", m.ID)
			return nil
		},
	}

	registerRememberFlags(cmd, &f)
	return cmd
}

// newSupersedeCmd builds "mom supersede <old-id>": creates a new memory
// (same flags as "mom remember") that replaces old-id via
// internal/memory.Store.Supersede.
func newSupersedeCmd() *cobra.Command {
	var f rememberFlags

	cmd := &cobra.Command{
		Use:   "supersede <old-id>",
		Short: "Mark a memory as superseded by a new one",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			oldID := args[0]

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			// No directory fallback here: the replacement keeps the old
			// memory's scope wherever the command is run from.
			m, err := buildMemory(&f, "", "")
			if err != nil {
				return err
			}

			store := memory.NewStore(sqlDB)
			old, err := store.Get(ctx, oldID)
			if err != nil {
				return fmt.Errorf("supersede %q: %w", oldID, err)
			}
			m.InheritScope(old)

			newMemory, err := store.Supersede(ctx, oldID, m)
			if err != nil {
				return fmt.Errorf("supersede %q: %w", oldID, err)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "%s\n", newMemory.ID)
			return nil
		},
	}

	registerRememberFlags(cmd, &f)
	// A supersession's replacement is, by default, the new authoritative
	// head of the chain rather than an unreviewed candidate — unlike a
	// brand-new "mom remember", which has no prior verified knowledge to
	// immediately replace.
	_ = cmd.Flags().Set("status", string(memory.StatusActive))
	return cmd
}

// printMemory prints the full detail of a memory: id, type, status, its
// mom:// reference (§57 — the format an external system such as Punakawan
// would persist to point back at this memory without copying it), scope,
// title, summary, body, tags, and evidence.
func printMemory(w io.Writer, m *memory.Memory) {
	fmt.Fprintf(w, "id:         %s\n", m.ID)
	fmt.Fprintf(w, "type:       %s\n", m.Type)
	fmt.Fprintf(w, "status:     %s\n", m.Status)
	fmt.Fprintf(w, "reference:  %s\n", memory.MomReference(m.Type, m.ID))
	if m.ProjectID.Valid {
		fmt.Fprintf(w, "project:    %s\n", m.ProjectID.String)
	}
	if m.Organization.Valid {
		fmt.Fprintf(w, "org:        %s\n", m.Organization.String)
	}
	if m.Component.Valid {
		fmt.Fprintf(w, "component:  %s\n", m.Component.String)
	}
	if m.WorkstreamID.Valid {
		fmt.Fprintf(w, "workstream: %s\n", m.WorkstreamID.String)
	}
	if m.SupersedesID.Valid {
		fmt.Fprintf(w, "supersedes: %s\n", m.SupersedesID.String)
	}
	fmt.Fprintf(w, "title:      %s\n", m.Title)
	fmt.Fprintf(w, "summary:    %s\n", m.Summary)
	if m.Body.Valid && m.Body.String != "" {
		fmt.Fprintf(w, "body:\n%s\n", m.Body.String)
	}
	if len(m.Tags) > 0 {
		fmt.Fprintf(w, "tags:       %s\n", strings.Join(m.Tags, ", "))
	}
	if len(m.Evidence) > 0 {
		fmt.Fprintln(w, "evidence:")
		for _, e := range m.Evidence {
			fmt.Fprintf(w, "  - %s\n", e)
		}
	}
}

// memoryIDPrefixes maps each memory type to the letter its auto-generated
// ids are prefixed with. This is a CLI-local convenience, not a durable
// numbering scheme (there is no shared counter, unlike the plan's own
// sequential-looking examples such as "D041") — good enough for a human to
// eyeball a memory's type from its id, without needing a real id-issuing
// service, which is out of scope for this task.
var memoryIDPrefixes = map[memory.MemoryType]string{
	memory.TypeDecision:         "D",
	memory.TypeConstraint:       "C",
	memory.TypeLearning:         "L",
	memory.TypeAntiPattern:      "A",
	memory.TypeConvention:       "V",
	memory.TypeRejectedApproach: "R",
	memory.TypeWorkstreamState:  "W",
}

// generateMemoryID builds a random, collision-resistant id for typ: its
// letter prefix (memoryIDPrefixes) followed by 4 bytes of crypto/rand
// entropy, hex-encoded (e.g. "D-3f9a1c2b").
func generateMemoryID(typ memory.MemoryType) (string, error) {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate memory id: %w", err)
	}
	prefix := memoryIDPrefixes[typ]
	if prefix == "" {
		prefix = "M"
	}
	return prefix + "-" + hex.EncodeToString(buf), nil
}

// nullString wraps s as a valid sql.NullString, or an invalid (NULL) one
// when s is empty.
func nullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

// splitCSV splits a comma-separated flag value into its trimmed,
// non-empty parts. An empty input yields a nil slice.
func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// organizationOf derives the organization segment of a detected project
// key (see internal/project.Organization), returning "" for an empty key
// or a local (remote-less) project key.
func organizationOf(projectKey string) string {
	if projectKey == "" {
		return ""
	}
	return project.Organization(projectKey)
}
