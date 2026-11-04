package cmd

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// searchKinds are the subject kinds GET /api/v1/search indexes (WL-REQ-261).
var searchKinds = []string{"doc", "task", "skill"}

// newSearchCmd builds `lode search`, the corpus-wide hybrid search (WL-REQ-261).
//
// It is one of the three cross-entity readers WL-REQ-305 L7 puts at the top level:
// it answers over documents, tasks and skills at once, so no
// `lode <entity> <verb>` spelling (L1) is true of it. `lode show` and
// `lode diff` are the others, and the split is what the caller supplies — show
// resolves one known reference to one subject, diff compares two versions of
// one, search takes an unknown reference and returns a ranking.
func newSearchCmd() *cobra.Command {
	var (
		kinds          []string
		mode           string
		limit          int
		includeRetired bool
		includePlans   bool
		includeDrafts  bool
		scope          scopeFlags
	)
	cmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Search documents, tasks and skills by meaning and by exact token",
		Long: "Search the indexed corpus (WL-REQ-259, WL-REQ-1714). Two retrieval arms\n" +
			"run and their rankings are fused: one over embeddings, which answers a\n" +
			"question phrased differently from the text, and one lexical, which\n" +
			"answers an identifier query the embedding cannot. Every argument joins\n" +
			"into one query, so a question needs no quoting.\n\n" +
			"Each line is an address to act on, its fused score, and the subject's\n" +
			"title:\n\n" +
			"  WL-SPEC-75 §9.1   0.032  Tables\n\n" +
			"A server with no embedding provider answers with the lexical arm alone\n" +
			"and says so on stderr; the results are real, just narrower.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig()
			if err != nil {
				return err
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			resp, raw, err := c.Search(cmd.Context(), model.SearchParams{
				Q:              strings.Join(args, " "),
				Kind:           kinds,
				Mode:           mode,
				Limit:          limit,
				Project:        sc.Project,
				IncludeRetired: includeRetired,
				IncludePlans:   includePlans,
				IncludeDrafts:  includeDrafts,
			})
			if err != nil {
				return err
			}
			// A degraded instance is a notice, never a failure: it answered.
			cli.SearchNotice(cmd.ErrOrStderr(), resp)
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			// The document ids a hit carries are row ids; the reference a
			// reader cites costs one list request, and only when the results
			// hold a document at all.
			var docRefs map[int64]string
			for _, h := range resp.Hits {
				if h.Kind == "doc" {
					docRefs = c.DocRefs(cmd.Context(), sc.Project)
					break
				}
			}
			cli.SearchTable(cmd.OutOrStdout(), resp.Hits, docRefs)
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&kinds, "kind", nil,
		"limit to these subject kinds: doc, task, skill (repeatable; default all three)")
	completeFlagValues(cmd, "kind", searchKinds)
	cmd.Flags().StringVar(&mode, "mode", "",
		"retrieval mode: hybrid (default), dense or lexical — for comparing the arms on a real query")
	cmd.Flags().IntVar(&limit, "limit", 0, "max hits to return (default 20)")
	cmd.Flags().BoolVar(&includeRetired, "include-retired", false,
		"also return withdrawn and superseded docs, withdrawn rules' sections and abandoned tasks")
	cmd.Flags().BoolVar(&includePlans, "include-plans", false, "also return plans")
	cmd.Flags().BoolVar(&includeDrafts, "include-drafts", false, "also return draft docs and draft tasks")
	addScopeFlags(cmd, &scope, "search only this project's corpus")
	return cmd
}

func init() { rootCmd.AddCommand(newSearchCmd()) }
