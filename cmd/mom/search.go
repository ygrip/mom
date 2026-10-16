// search.go wires "mom search <query>" (mom-bbw.14): an explicit,
// human-facing search over memories, printed as a scannable
// "<id>  <score>  <status>  <title>" list per §26's example ("D041  0.94
// Remote driver selection") — this is the command that shows the composite
// score number explicitly; "mom context" does not (see context.go's doc
// comment).
//
// Implementation choice: this reuses retrieval.SearchWithStatus, the same
// scoped/ranked path "mom context" uses for its default "latest" filter
// (which is exactly retrieval.RetrieveEligible), widened via --status to
// reach candidate/superseded memories that automatic context always
// hard-excludes — the "explicit deeper search" escalation §15/§25.1
// describes (mom-5w5.6).
package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"mom/internal/config"
	"mom/internal/project"
	"mom/internal/retrieval"
)

// newSearchCmd builds "mom search <query...>".
func newSearchCmd() *cobra.Command {
	var status string
	var projectFlag string
	var dirFlag string
	var limitFlag int

	cmd := &cobra.Command{
		Use:   "search <query...>",
		Short: "Search stored memories",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			if !retrieval.ValidStatusFilter(status) {
				return fmt.Errorf("search: unknown --status %q (want all, candidate, superseded, or latest)", status)
			}
			if limitFlag < 0 {
				return fmt.Errorf("search: --limit must be positive, got %d", limitFlag)
			}

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			cfg, err := config.LoadDefault()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			// --project is the caller deliberately naming a project (or "*"
			// for all of them); resolve it onto the one stored key it can
			// mean. Without it the project is the one detected from the
			// working directory, and results never leave it.
			projectKey := ""
			allProjects := false
			if projectFlag != "" {
				projectKey, allProjects, err = resolveProjectFlag(ctx, sqlDB, projectFlag)
			} else {
				projectKey, err = currentProjectKey(ctx, sqlDB, dirFlag)
			}
			if err != nil {
				return err
			}

			effective, err := project.NewConfigOverrideStore(sqlDB).Effective(ctx, projectKey, *cfg)
			if err != nil {
				return fmt.Errorf("load project config: %w", err)
			}
			cfg = &effective

			q := retrieval.Query{Text: strings.Join(args, " ")}
			req := retrieval.RequestScope{
				ProjectID:    projectKey,
				Organization: project.Organization(projectKey),
			}
			switch {
			case allProjects:
				req = retrieval.RequestScope{AllProjects: true}
			case projectFlag != "":
				// --project is a hard SQL-level filter too, not just a
				// ranking scope: an explicit project override is the caller
				// deliberately asking to search a specific project, so a
				// result outside it should never surface, matching the MCP
				// mom_search "project" filter's existing behavior
				// (internal/daemon/dispatch.go's dispatchSearch).
				q.ProjectID = &projectKey
			}
			rankCfg := retrieval.RankConfig{
				MinimumScore: cfg.Context.MinimumScore,
				MaxMemories:  cfg.Context.MaxMemories,
			}
			// --limit (default 0 = unset) overrides the config-driven
			// MaxMemories default for this invocation only, mirroring the MCP
			// mom_search "limit" argument's behavior (internal/daemon/
			// dispatch.go's dispatchSearch): it raises/lowers how many
			// results actually come back, not just the SQL candidate-fetch
			// cap, clamped to retrieval.DefaultLimit.
			if limitFlag > 0 {
				limit := retrieval.ClampExplicitLimit(limitFlag)
				q.Limit = limit
				rankCfg.MaxMemories = limit
			}

			results, err := retrieval.SearchWithStatus(ctx, sqlDB, q, req, time.Now(), rankCfg, retrieval.StatusFilter(status))
			if err != nil {
				return fmt.Errorf("search: %w", err)
			}

			if len(results) == 0 {
				if projectFlag != "" && !allProjects {
					if note, ok := projectSuggestionNote(ctx, sqlDB, projectKey); ok {
						fmt.Fprintln(cmd.ErrOrStderr(), note)
						return nil
					}
				}
				if status == string(retrieval.StatusFilterLatest) || status == "" {
					broader, broaderErr := retrieval.SearchWithStatus(ctx, sqlDB, q, req, time.Now(), rankCfg, retrieval.StatusFilterAll)
					if broaderErr == nil && len(broader) > 0 {
						fmt.Fprintf(cmd.ErrOrStderr(),
							"mom: no matches under default filters; %d candidate/superseded memory(ies) match -- try --status=all\n",
							len(broader))
						return nil
					}
				}
				fmt.Fprintln(cmd.ErrOrStderr(), "mom: no matches found")
				return nil
			}

			out := cmd.OutOrStdout()
			for _, r := range results {
				fmt.Fprintf(out, "%s  %.2f  %-10s  %s\n", r.Memory.ID, r.CompositeScore, string(r.Memory.Status), r.Memory.Title)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&status, "status", string(retrieval.StatusFilterLatest),
		"status breadth filter: latest (default, matches automatic retrieval), all, candidate, or superseded")
	cmd.Flags().StringVar(&projectFlag, "project", "",
		"search this project instead of the one detected from the current working directory, and only that one "+
			"(see \"mom project list\"); \"*\" searches every project")
	cmd.Flags().StringVar(&dirFlag, "dir", "",
		"run as if invoked from this directory instead of the current working directory")
	cmd.Flags().IntVar(&limitFlag, "limit", 0,
		"maximum number of results to return, overriding the configured default (0 = use the configured default)")

	return cmd
}
