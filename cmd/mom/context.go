// context.go wires "mom context <task>" (mom-bbw.14), mom's flagship
// command: it assembles and prints the same "[MOM]" context block that a
// coding-agent hook would inject automatically, but invokable directly and
// without a running daemon.
package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"mom/internal/config"
	"mom/internal/project"
	"mom/internal/retrieval"
)

// newContextCmd builds "mom context <task description...>".
//
// Zero-result handling (§13.2 "return no memory context... never fill the
// budget merely because space exists" is a success, not an error): stdout
// stays completely clean in that case — nothing is printed there — and a
// short one-line note goes to stderr instead, so scripts piping stdout
// never see noise but a human running the command interactively still gets
// visible confirmation that mom ran and simply found nothing relevant.
func newContextCmd() *cobra.Command {
	var explain bool
	var projectFlag string
	var dirFlag string

	cmd := &cobra.Command{
		Use:   "context <task description...>",
		Short: "Print assembled memory context for a task",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			cfg, err := config.LoadDefault()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			// --project names a project (or "*" for all of them) on purpose;
			// it is resolved onto the one stored key it can mean. Without it
			// the project is the one detected from the working directory,
			// and the context never leaves it.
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
				// See search.go's identical --project handling: an explicit
				// override is a hard SQL-level filter, not just a ranking
				// scope.
				q.ProjectID = &projectKey
			}
			rankCfg := retrieval.RankConfig{
				MinimumScore: cfg.Context.MinimumScore,
				MaxMemories:  cfg.Context.MaxMemories,
			}

			results, err := retrieval.RetrieveEligible(ctx, sqlDB, q, req, time.Now(), rankCfg)
			if err != nil {
				return fmt.Errorf("retrieve context: %w", err)
			}

			if len(results) == 0 && projectFlag != "" && !allProjects {
				if note, ok := projectSuggestionNote(ctx, sqlDB, projectKey); ok {
					fmt.Fprintln(cmd.ErrOrStderr(), note)
					return nil
				}
			}

			if explain {
				return printExplain(cmd.OutOrStdout(), cmd.ErrOrStderr(), results)
			}

			rendered := retrieval.Render(results, cfg.Context.TargetTokens, cfg.Context.MaxTokens)
			if rendered == "" {
				fmt.Fprintln(cmd.ErrOrStderr(), "mom: no relevant memory context found")
				return nil
			}

			fmt.Fprintln(cmd.OutOrStdout(), rendered)
			return nil
		},
	}

	cmd.Flags().BoolVar(&explain, "explain", false, "print a per-memory ranking factor breakdown instead of the assembled context")
	cmd.Flags().StringVar(&projectFlag, "project", "",
		"assemble context for this project instead of the one detected from the current working directory, and only that one "+
			"(see \"mom project list\"); \"*\" assembles it from every project")
	cmd.Flags().StringVar(&dirFlag, "dir", "",
		"run as if invoked from this directory instead of the current working directory")

	return cmd
}

// printExplain renders the mom-bbw.15 "mom context --explain" debug view: one
// block per RankedResult showing the CompositeScore and every individual
// factor that multiplies together to produce it (§13's
//
//	lexical_relevance × scope_score × confidence_score × status_score ×
//	importance_score × recency_adjustment
//
// formula, computed by internal/retrieval's Rank/score). Every value printed
// here is read directly off the RankedResult — nothing is recomputed — so
// the printed factors are guaranteed to be the exact ones that produced
// CompositeScore, per the issue's acceptance criterion that the breakdown
// "multiply to the reported final score".
//
// The format is fixed (labels, order, and %.4f precision) so it is stable
// enough for a test to exact-match or parse, matching the empty-context
// convention elsewhere in this file: on zero results, stdout stays clean and
// a short note goes to stderr instead.
func printExplain(stdout, stderr io.Writer, results []retrieval.RankedResult) error {
	if len(results) == 0 {
		fmt.Fprintln(stderr, "mom: no relevant memory context found")
		return nil
	}

	for i, r := range results {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		fmt.Fprintln(stdout, r.Memory.ID)
		fmt.Fprintf(stdout, "score: %.4f\n", r.CompositeScore)
		fmt.Fprintf(stdout, "  lexical:    %.4f\n", r.LexicalRelevance)
		fmt.Fprintf(stdout, "  scope:      %.4f\n", r.ScopeScore)
		fmt.Fprintf(stdout, "  confidence: %.4f\n", r.ConfidenceScore)
		fmt.Fprintf(stdout, "  status:     %.4f\n", r.StatusScore)
		fmt.Fprintf(stdout, "  importance: %.4f\n", r.ImportanceScore)
		fmt.Fprintf(stdout, "  recency:    %.4f\n", r.RecencyAdjustment)
	}
	return nil
}
