package cmd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// newRuleCmd is the design-rule entity group. `lode rule show` and `lode show WL-REQ-<n>` read one rule.
func newRuleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rule",
		Short: "Design rules: add, accept, show or list them, edit one, list its versions or what refers to it, link or unlink it to another, arrange it in a spec, list terms",
	}
	cmd.AddCommand(newRuleAddCmd(), newRuleAcceptCmd(), newRuleArrangeCmd(), newRuleUnarrangeCmd(), newRuleShowCmd(), newRuleListCmd(), newRuleLintCmd(), newRuleEditCmd(), newRuleVersionsCmd(), newRuleReferrersCmd(), newRuleLinkCmd(), newRuleUnlinkCmd(), newRuleSetCmd(), newRuleSupersedeCmd(), newRuleTermsCmd(), newDeriveCmd("rule"), newRenameCmd("rule"))
	return cmd
}

// newRuleAddCmd is `lode rule add`: a rule in the current project, arranged
// in no document, at draft version 1 and owned by the caller (WL-REQ-1296).
func newRuleAddCmd() *cobra.Command {
	var scope scopeFlags
	var heading, file, kind string
	var tags []string
	cmd := &cobra.Command{
		Use:         "add --heading <text> --file <body>",
		Annotations: remote(),
		Short:       "Add a rule arranged in no document, as a draft owned by you",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(heading) == "" {
				return errors.New("no heading: pass --heading <text>")
			}
			body, err := readBodyFile(cmd, file)
			if err != nil {
				return err
			}
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			if sc.Project == "" {
				return errNoProject
			}
			rule, raw, err := c.AddRule(cmd.Context(), model.AddRuleInput{
				Project: sc.Project, Heading: model.Markdown(strings.TrimSpace(heading)), Body: model.Markdown(body), Tags: tags, Kind: kind,
			})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RuleRender(cmd.OutOrStdout(), rule)
			return nil
		},
	}
	cmd.Flags().StringVar(&heading, "heading", "", "the rule's heading (required)")
	cmd.Flags().StringVar(&file, "file", "", `file holding the rule's body ("-" for stdin) (required)`)
	pathFlag(cmd, "file", true)
	cmd.Flags().StringArrayVar(&tags, "tag", nil, "a tag for the rule; repeat for more")
	cmd.Flags().StringVar(&kind, "kind", designdoc.RuleKindRequirement, "the rule's kind: "+strings.Join(designdoc.RuleKinds, ", "))
	completeFlagValues(cmd, "kind", designdoc.RuleKinds)
	addScopeFlags(cmd, &scope, "project id")
	return cmd
}

// newRuleAcceptCmd is `lode rule accept <ref>`: the owner accepts the rule's
// newest draft version.
func newRuleAcceptCmd() *cobra.Command {
	var in model.AcceptRuleInput
	cmd := &cobra.Command{
		Use:               "accept <ref>",
		Annotations:       remote(),
		Short:             "Accept a rule's newest draft version (owner only); the specs arranging it move to it",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: ruleRefAt(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			rule, raw, err := c.AcceptRule(cmd.Context(), args[0], in)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RuleRender(cmd.OutOrStdout(), rule)
			return nil
		},
	}
	cmd.Flags().BoolVar(&in.Substantive, "substantive", false,
		"judge the version substantive (WL-REQ-171): mark covering plans stale and, when several specs arrange the rule and another reviewer owes an approval, mint a review")
	return cmd
}

// newRuleArrangeCmd is `lode rule arrange <spec> <rule>`: place an existing
// rule in a spec, in place on a draft or in the candidate revision of an
// accepted spec (WL-REQ-1297).
func newRuleArrangeCmd() *cobra.Command {
	var in model.ArrangeRuleInput
	cmd := &cobra.Command{
		Use:         "arrange <spec> <rule>",
		Annotations: remote(),
		Short:       "Place an existing rule in a spec; an accepted spec gets it in its candidate revision",
		Args:        cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			in.Rule = args[1]
			rule, raw, err := c.ArrangeRule(cmd.Context(), id, in)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RuleRender(cmd.OutOrStdout(), rule)
			return nil
		},
	}
	cmd.Flags().StringVar(&in.After, "after", "", "place it after this rule or section anchor, at the same depth")
	cmd.Flags().StringVar(&in.Under, "under", "", "place it as the last child of this rule or section anchor")
	cmd.MarkFlagsMutuallyExclusive("after", "under")
	return cmd
}

// newRuleUnarrangeCmd is `lode rule unarrange <spec> <rule>`: remove a rule
// from a spec without withdrawing it.
func newRuleUnarrangeCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "unarrange <spec> <rule>",
		Annotations: remote(),
		Short:       "Remove a rule from a spec without withdrawing it; an accepted spec loses it in its candidate revision",
		Args:        cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			rule, raw, err := c.UnarrangeRule(cmd.Context(), id, args[1])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RuleRender(cmd.OutOrStdout(), rule)
			return nil
		},
	}
}

func newRuleShowCmd() *cobra.Command {
	var version int
	var inline, closure bool
	cmd := &cobra.Command{
		Use:               "show <ref>",
		Annotations:       remote(),
		ValidArgsFunction: ruleRefAt(0),
		Short:             "Show a rule: its status, version, placements and text",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if closure {
				if cmd.Flags().Changed("version") {
					return errors.New("--closure reads the current version; drop --version")
				}
				return runRuleClosure(cmd, args[0])
			}
			return runRuleShow(cmd, args[0], version, cmd.Flags().Changed("version"), inline)
		},
	}
	cmd.Flags().IntVar(&version, "version", 0, "show one version of the rule")
	cmd.Flags().BoolVar(&inline, "inline", false, "fold the rules that amend this one in beneath its text")
	cmd.Flags().BoolVar(&closure, "closure", false, "list the rule with every rule reachable over refines and specDependsOn")
	return cmd
}

// newRuleLintCmd is `lode rule lint`: the project's rules against the corpus
// targets (WL-REQ-1367). It exits non-zero on any finding but a rule with
// one context edge or a converted heading, which are reports, not verdicts.
func newRuleLintCmd() *cobra.Command {
	var scope scopeFlags
	cmd := &cobra.Command{
		Use:         "lint",
		Annotations: remote(),
		Short:       "Report rules per spec, closure sizes, unresolved term marks, conflicts, positional and unresolved references, and converted headings",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			l, raw, err := c.RuleLint(cmd.Context(), sc.Project)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
			} else {
				cli.RuleLintRender(cmd.OutOrStdout(), l)
			}
			n := 0
			for _, f := range l.Findings {
				if f.Check != "one-context-edge" && f.Check != "converted-heading" {
					n++
				}
			}
			if n > 0 {
				return fmt.Errorf("%d rule finding(s)", n)
			}
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "lint this project's rules")
	return cmd
}

func newRuleListCmd() *cobra.Command {
	var scope scopeFlags
	var doc, status string
	cmd := &cobra.Command{
		Use:         "list",
		Annotations: remote(),
		Short:       "List rules, or one document's rules in arrangement order (withdrawn and superseded are hidden unless requested with --status)",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			// --doc already names its project, so the default scope would
			// only hide a document from another project.
			var project string
			if doc == "" || cmd.Flags().Changed("project") || cmd.Flags().Changed("repo") {
				sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
				if err != nil {
					return err
				}
				project = sc.Project
			}
			rules, raw, err := c.ListRules(cmd.Context(), model.RuleListParams{
				Project: project, Doc: doc, Status: status, HideTerminal: status == "",
			})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RulesTable(cmd.OutOrStdout(), rules)
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "filter by project id")
	cmd.Flags().StringVar(&doc, "doc", "", "only the rules a document arranges, in order, e.g. WL-SPEC-73")
	cmd.Flags().StringVar(&status, "status", "", "filter by status: draft, accepted, superseded, withdrawn, or all to include withdrawn and superseded rules")
	cmd.RegisterFlagCompletionFunc("doc", docRefAt(0))
	completeFlagValues(cmd, "status", []string{"draft", "accepted", "superseded", "withdrawn", "all"})
	return cmd
}

func newRuleEditCmd() *cobra.Command {
	var file, heading string
	cmd := &cobra.Command{
		Use:         "edit <ref>",
		Annotations: remote(),
		Short:       "Write a rule's next draft version (body and heading) from a file",
		Args:        cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := readBodyFile(cmd, file)
			if err != nil {
				return err
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			// h resolves locally rather than reassigning the closure-captured
			// heading flag variable: RunE can run more than once in a
			// process (tests), and mutating heading would leak the first
			// run's resolved value into the second.
			h := heading
			if h == "" {
				current, _, err := c.GetRule(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				h = string(current.Heading)
			}
			rule, raw, err := c.EditRule(cmd.Context(), args[0], model.EditRuleInput{Heading: model.Markdown(strings.TrimSpace(h)), Body: model.Markdown(body)})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RuleRender(cmd.OutOrStdout(), rule)
			// A spec arranging an older version keeps showing it
			// (WL-REQ-1298); say what moves it.
			for _, a := range rule.ArrangedIn {
				if rule.Status == "draft" && a.RuleVersion < rule.Version {
					cli.Fprintf(cmd.OutOrStdout(), "\nSpecs arranging %s show this draft once you run lode rule accept %s.\n", rule.Ref, rule.Ref)
					break
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", `file holding the new body, the text under the heading ("-" for stdin) (required)`)
	pathFlag(cmd, "file", true)
	cmd.Flags().StringVar(&heading, "heading", "", "new heading text; unchanged when omitted")
	return cmd
}

// edgeTypeFlagTypes maps each edge-type flag to its wl: type, walked in this
// order by edgeTypeFlags's resolver.
var edgeTypeFlagTypes = []struct{ flag, typ string }{
	{"refines", "refines"},
	{"spec-depends-on", "specDependsOn"},
	{"constrains", "constrains"},
	{"conflicts-with", "conflictsWith"},
	{"references", "references"},
	{"amends", "amends"},
	{"derived-from", "wasDerivedFrom"},
	{"build-depends-on", "buildDependsOn"},
	{"deploy-depends-on", "deployDependsOn"},
}

// edgeTypeFlags binds the edge-type flags and returns a resolver that
// yields the wl: type and target of whichever one the caller set.
// MarkFlagsOneRequired and MarkFlagsMutuallyExclusive guarantee exactly one
// is set before RunE runs, so the resolver itself cannot fail. It checks
// Changed rather than a non-empty value, so `--refines ""` still resolves to
// "refines" instead of silently falling through to another type. --needs is
// refused, naming the flag that replaced it (WL-REQ-1901).
func edgeTypeFlags(cmd *cobra.Command) func() (typ, target string) {
	vals := map[string]*string{}
	for _, e := range edgeTypeFlagTypes {
		v := cmd.Flags().String(e.flag, "", edgeFlagUsage[e.flag])
		vals[e.flag] = v
	}
	cmd.MarkFlagsOneRequired("refines", "spec-depends-on", "constrains", "conflicts-with", "references", "amends", "derived-from", "build-depends-on", "deploy-depends-on")
	cmd.MarkFlagsMutuallyExclusive("refines", "spec-depends-on", "constrains", "conflicts-with", "references", "amends", "derived-from", "build-depends-on", "deploy-depends-on")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		var unknown *pflag.NotExistError
		if errors.As(err, &unknown) && unknown.GetSpecifiedName() == "needs" {
			return errors.New("--needs is replaced by --spec-depends-on (WL-REQ-1901)")
		}
		return err
	})
	return func() (string, string) {
		for _, e := range edgeTypeFlagTypes {
			if cmd.Flags().Changed(e.flag) {
				return e.typ, *vals[e.flag]
			}
		}
		return "", ""
	}
}

// edgeFlagUsage holds each edge-type flag's help text, keyed the same as
// edgeTypeFlagTypes.
var edgeFlagUsage = map[string]string{
	"refines":           "rule this one narrows or details",
	"spec-depends-on":   "rule this one cannot be applied without (its context closure, WL-REQ-1901)",
	"constrains":        "rule this one must hold alongside",
	"conflicts-with":    "rule this one is in recorded tension with",
	"references":        "rule this one points at (a derived edge is written for you when the text names it)",
	"amends":            "rule this one changes the reading of without replacing it (folded in by lode show --inline)",
	"derived-from":      "rule this one was derived from, e.g. by a split (supersedes is written by lode rule supersede, not this flag)",
	"build-depends-on":  "rule whose governed code this rule's governed code needs on main first (outside the closure; derives buildDependsOn task edges, WL-REQ-1901)",
	"deploy-depends-on": "rule whose governed work must be deployed before this rule's (outside the closure, WL-REQ-1901)",
}

func newRuleLinkCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "link <ref>",
		Annotations: remote(),
		Short:       "Relate a rule to another: --refines, --spec-depends-on, --constrains, --conflicts-with, --references, --amends, --derived-from, --build-depends-on or --deploy-depends-on <ref>",
		Args:        cobra.ExactArgs(1),
	}
	typ := edgeTypeFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		c, err := newAPIClient(cmd)
		if err != nil {
			return err
		}
		t, to := typ()
		raw, err := c.LinkRules(cmd.Context(), args[0], model.RuleEdgeInput{Type: t, To: to})
		if err != nil {
			return err
		}
		if jsonOut(cmd) {
			printRaw(cmd, raw)
			return nil
		}
		cli.Fprintf(cmd.OutOrStdout(), "%s %s %s\n", args[0], t, to)
		return nil
	}
	return cmd
}

func newRuleUnlinkCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "unlink <ref>",
		Annotations: remote(),
		Short:       "Remove a relation written with rule link",
		Args:        cobra.ExactArgs(1),
	}
	typ := edgeTypeFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		c, err := newAPIClient(cmd)
		if err != nil {
			return err
		}
		t, to := typ()
		raw, err := c.UnlinkRules(cmd.Context(), args[0], model.RuleEdgeInput{Type: t, To: to})
		if err != nil {
			return err
		}
		if jsonOut(cmd) {
			printRaw(cmd, raw)
			return nil
		}
		cli.Fprintf(cmd.OutOrStdout(), "%s no longer %s %s\n", args[0], t, to)
		return nil
	}
	return cmd
}

// newRuleSetCmd is `lode rule set`: owner and tags. Each field
// takes its own positional shape (owner one actor, tags any number), so the
// field is a subcommand rather than a leading argument the way `project set`
// groups its fields (WL-489). The kind is `lode rule set <ref> --kind <kind>`
// (WL-REQ-165) and a definition's concept IRI `--concept <iri>` (WL-REQ-1368): a
// ref never collides with a subcommand name.
func newRuleSetCmd() *cobra.Command {
	var kind, concept string
	cmd := &cobra.Command{
		Use:               "set <ref> [--kind <kind>] [--concept <iri>]",
		Annotations:       remote(),
		Short:             "Set a rule's kind, concept IRI, owner or tags",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: ruleRefAt(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			var in model.RuleMetaInput
			if cmd.Flags().Changed("kind") {
				in.Kind = &kind
			}
			if cmd.Flags().Changed("concept") {
				in.Concept = &concept
			}
			if in.Kind == nil && in.Concept == nil {
				return errors.New("name a field: --kind <kind>, --concept <iri>, or the owner or tags subcommand")
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			rule, raw, err := c.SetRuleMeta(cmd.Context(), args[0], in)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RuleRender(cmd.OutOrStdout(), rule)
			return nil
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "the rule's kind: "+strings.Join(ns.Schemes["RuleKind"], ", "))
	cmd.Flags().StringVar(&concept, "concept", "", `a definition's concept IRI from ns/concept.ttl, e.g. `+ns.ConceptNS+`requirement; "" clears it`)
	completeFlagValues(cmd, "kind", ns.Schemes["RuleKind"])
	cmd.AddCommand(newRuleSetOwnerCmd(), newRuleSetTagsCmd())
	return cmd
}

// newRuleSetOwnerCmd is `lode rule set owner <ref> <actor>`. "" clears
// the owner. "-" is deliberately not a second spelling for that: everywhere
// else in this tree "-" means "read from stdin" (task.go, doc.go), and
// reusing it here for "clear" would give it two contradictory meanings.
func newRuleSetOwnerCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "owner <ref> <actor>",
		Annotations: remote(),
		Short:       `Set a rule's owner; "" clears it`,
		Args:        cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			owner := args[1]
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			rule, raw, err := c.SetRuleMeta(cmd.Context(), args[0], model.RuleMetaInput{Owner: &owner})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RuleRender(cmd.OutOrStdout(), rule)
			return nil
		},
	}
}

// newRuleSetTagsCmd is `lode rule set tags <ref> [tag ...]`. Naming no
// tags clears the list: Tags is always a present, non-nil pointer to a
// possibly-empty slice, so an omitted list still replaces whatever was set
// rather than being read as "leave it alone".
func newRuleSetTagsCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "tags <ref> [tag ...]",
		Annotations: remote(),
		Short:       "Replace a rule's tags; naming none clears them",
		Args:        cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tags := append([]string{}, args[1:]...)
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			rule, raw, err := c.SetRuleMeta(cmd.Context(), args[0], model.RuleMetaInput{Tags: &tags})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RuleRender(cmd.OutOrStdout(), rule)
			return nil
		},
	}
}

func newRuleVersionsCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "versions <ref>",
		Annotations: remote(),
		Short:       "List a rule's versions, newest first",
		Args:        cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			vs, raw, err := c.ListRuleVersions(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RuleVersionsTable(cmd.OutOrStdout(), vs)
			return nil
		},
	}
}

// newRuleReferrersCmd is `lode rule referrers <ref>` (WL-REQ-1974): what an
// author reads before changing or withdrawing a rule.
func newRuleReferrersCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "referrers <ref>",
		Annotations:       remote(),
		Short:             "List everything that points to a rule, marking what makes a new version substantive",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: ruleRefAt(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			refs, raw, err := c.RuleReferrers(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RuleReferrersTable(cmd.OutOrStdout(), refs.Referrers)
			return nil
		},
	}
}

// newRuleSupersedeCmd is `lode rule supersede --map <file>`: the
// refactor primitive. The map decides what applying it changes; this command
// only reads and parses it and hands the entries to the store through the
// API, the way every other write in this package defers the decision to the
// server.
func newRuleSupersedeCmd() *cobra.Command {
	var mapFile string
	var dryRun bool
	var scope scopeFlags
	cmd := &cobra.Command{
		Use:         "supersede",
		Annotations: remote(),
		Short:       "Apply a refactor map: withdraw old rules and link each to its successors (S24)",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if mapFile == "" {
				return errors.New(`no map: pass --map <file>, or "-" to read it from stdin`)
			}
			content, err := resolveBody("", mapFile, cmd.InOrStdin())
			if err != nil {
				return err
			}
			entries, err := parseSupersedeMap(content)
			if err != nil {
				return err
			}
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			if sc.Project == "" {
				return errNoProject
			}
			res, raw, err := c.SupersedeRules(cmd.Context(), sc.Project, model.SupersedeInput{Entries: entries, DryRun: dryRun})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.SupersedeRender(cmd.OutOrStdout(), res)
			return nil
		},
	}
	cmd.Flags().StringVar(&mapFile, "map", "", `file holding the refactor map, one entry per line ("-" for stdin) (required)`)
	pathFlag(cmd, "map", true)
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "resolve and report what would change, without writing")
	addScopeFlags(cmd, &scope, "project id")
	return cmd
}

// parseSupersedeMap parses a refactor map: one entry per line, "<old> ->
// <new> [<new> ...]", or "<old> ->" to withdraw with no successor. A line
// whose first non-blank character is "#" is a comment (a ref may itself
// carry a "#" fragment, so only a leading "#" is treated as one); blank
// lines are ignored. A line with no "->" is an error naming its 1-based line
// number.
func parseSupersedeMap(content string) ([]model.SupersedeEntry, error) {
	var entries []model.SupersedeEntry
	for i, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		old, rest, ok := strings.Cut(line, "->")
		if !ok {
			return nil, fmt.Errorf("line %d: no \"->\": %q", i+1, raw)
		}
		old = strings.TrimSpace(old)
		if old == "" {
			return nil, fmt.Errorf("line %d: nothing before \"->\": %q", i+1, raw)
		}
		news := strings.Fields(rest)
		if len(news) == 0 {
			news = nil
		}
		entries = append(entries, model.SupersedeEntry{Old: old, New: news})
	}
	return entries, nil
}

// newRuleTermsCmd is `lode rule terms`: a project's definition rules with
// the slugs their term pages live under (WL-REQ-1368).
func newRuleTermsCmd() *cobra.Command {
	var scope scopeFlags
	cmd := &cobra.Command{
		Use:         "terms",
		Annotations: remote(),
		Short:       "List a project's definition rules with their term slugs",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			if sc.Project == "" {
				return errNoProject
			}
			terms, raw, err := c.ListTerms(cmd.Context(), sc.Project)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.TermsTable(cmd.OutOrStdout(), terms)
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "project id")
	return cmd
}
