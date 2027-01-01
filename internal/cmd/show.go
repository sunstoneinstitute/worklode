package cmd

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/refkind"
)

// typedID matches WL-REQ-168's <KEY>-<TYPE>-<n> grammar (generalized by WL-REQ-122
// to plans, milestones and deliverables), with an optional section-anchor fragment
// for the SPEC case. It is checked before taskID: a document reference
// must never parse as a task id (WL-REQ-168).
var typedID = regexp.MustCompile(`^([A-Z][A-Z0-9]{1,9})-([A-Z][A-Z0-9]*)-(\d+(?:-\d+)?)(#sec-[\w.\-]+)?$`)

// taskID matches a full task id ("WL-12"); bareTaskNumber (scope.go) covers
// the bare-number shorthand.
var taskID = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[0-9]+$`)

// targetKind is what `lode show <id>` classified its argument as.
type targetKind int

const (
	// targetTask: a bare task number or a full task id — dispatch to
	// runTaskShow.
	targetTask targetKind = iota
	// targetDoc: a SPEC, PLAN or retired ADR shorthand, or any other doc-ref shape — a
	// path, a filename, a number form, a bare slug — dispatch to runDocShow,
	// whose resolveDocRef owns the full grammar.
	targetDoc
	// targetMilestone: a MILE id — dispatch to runMilestoneShow.
	targetMilestone
	// targetDeliverable: a DEL id — dispatch to runDeliverableShow.
	targetDeliverable
	// targetRule: a RULE id — dispatch to runRuleShow.
	targetRule
	// targetUnknownType: a typed id whose <TYPE> segment names no known kind.
	targetUnknownType
	// targetUnclassified: matches no known shape at all.
	targetUnclassified
)

// showTarget is classify's result: the kind, plus the <TYPE> token for
// targetUnknownType, where the error message needs it.
type showTarget struct {
	Kind targetKind
	Type string
}

// classify decides what arg names, by grammar alone — no filesystem or
// network access, so it is table-testable without cobra or a server.
//
// The last arm routes every remaining doc-ref shape — a path, a filename, a
// number-plus-slug form, a bare slug — to resolveDocRef, which owns that
// grammar (WL-REQ-192); classify only recognizes the silhouette. A bare number
// is checked as a task first, so `lode show 45` stays task 45 — spec 45 is
// `--spec 45` or `WL-SPEC-45` (the grammar collision WL-129 records).
func classify(arg string) showTarget {
	// A rule ref reads through designdoc's grammar: WL-REQ-<n>, WL-RULE-<n> or WL-US-<n>.
	if _, ok := designdoc.ParseRuleRef(arg); ok {
		return showTarget{Kind: targetRule}
	}
	if m := typedID.FindStringSubmatch(arg); m != nil {
		typ := m[2]
		target, _ := refkind.Lookup(typ)
		switch target {
		case refkind.Doc:
			return showTarget{Kind: targetDoc}
		case refkind.Milestone:
			return showTarget{Kind: targetMilestone}
		case refkind.Deliverable:
			return showTarget{Kind: targetDeliverable}
		default:
			return showTarget{Kind: targetUnknownType, Type: typ}
		}
	}
	if bareTaskNumber.MatchString(arg) || taskID.MatchString(arg) {
		return showTarget{Kind: targetTask}
	}
	// Shape-match with any #fragment stripped; the fragment's own grammar is
	// resolveDocRef's business.
	if base, _ := designdoc.SplitFragment(arg); looksLikePath(base) || docRefShape.MatchString(base) {
		return showTarget{Kind: targetDoc}
	}
	return showTarget{Kind: targetUnclassified}
}

// docRefShape is the silhouette of resolveDocRef's non-path, non-shorthand
// forms: a lowercase slug, optionally digit-led ("025-documents-in-the-
// backbone"). Bare digits never reach it — the task arm runs first.
var docRefShape = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// showKinds lists the valid --kind values, and the seven per-kind flags, in
// the order the brief's surface documents them.
var showKinds = []string{"task", "spec", "plan", "milestone", "project", "deliverable"}

// showOrdinalShape validates a kind flag's value against its ordinal shape:
// every kind takes a bare integer, plans included since WL-REQ-122 put them on
// their project's sequence. project has no entry here — any non-empty string
// is a valid slug/id — and is checked separately.
var showOrdinalShape = map[string]*regexp.Regexp{
	"task":        bareTaskNumber,
	"spec":        bareTaskNumber,
	"milestone":   bareTaskNumber,
	"deliverable": bareTaskNumber,
	"plan":        bareTaskNumber,
}

func newShowCmd() *cobra.Command {
	var kind, taskFlag, specFlag, planFlag, milestoneFlag, projectFlag, deliverableFlag, section string
	var pager, inline, usage, closure bool
	var version int
	cmd := &cobra.Command{
		Use:               "show [id]",
		Annotations:       remote(),
		ValidArgsFunction: showRefs,
		Short:             "Show any entity by id or kind flag: a task, a design doc, a project",
		Long: `Show any entity, in one of two forms:

  lode show <id>                    classify the id and dispatch (a task,
                                    a document, a milestone, or a
                                    deliverable). A document is named
                                    by shorthand (WL-SPEC-77), slug
                                    (design-doc-queries), number-and-slug
                                    (025-documents-in-the-backbone), or
                                    corpus path/filename — the same refs
                                    the lode doc verbs resolve. A bare
                                    number is always a task; a document by
                                    bare number is --spec <n>.
  lode show --<kind> <ordinal>      name the kind and its bare ordinal
                                    directly, e.g. --spec 15, --task 12
  lode show --kind <K> <ordinal>    the generic form of the same thing

At most one of --task/--spec/--plan/--milestone/--project/--deliverable
and --kind may be given, and never together with a
positional id — the flag's value already is the id. --section (-s)
narrows a spec render to one section (and its subsections) by
anchor; -s 3 is shorthand for -s sec-3.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cleanupPager := withPager(cmd, pager)
			defer cleanupPager()

			flagValues := map[string]string{
				"task": taskFlag, "spec": specFlag, "plan": planFlag,
				"milestone": milestoneFlag, "project": projectFlag, "deliverable": deliverableFlag,
			}
			sectionSet := cmd.Flags().Changed("section")
			versionSet := cmd.Flags().Changed("version")

			var changedKind, changedValue string
			nChanged := 0
			for _, k := range showKinds {
				if cmd.Flags().Changed(k) {
					nChanged++
					changedKind, changedValue = k, flagValues[k]
				}
			}
			kindSet := cmd.Flags().Changed("kind")
			if kindSet {
				nChanged++
			}
			if nChanged > 1 {
				return errors.New("pass only one kind flag")
			}

			// No --kind or --<kind> flag ever names a rule (a rule is
			// reached by its WL-REQ-<n> ref), so --version on either
			// flag-routed path is always refused, before the kind is even
			// looked at.
			if versionSet && (kindSet || changedKind != "") {
				return errors.New("--version applies only to rules")
			}

			if closure {
				if versionSet || len(args) != 1 || nChanged > 0 || classify(args[0]).Kind != targetRule {
					return errors.New("--closure applies only to rules, by ref and at their current version")
				}
				return runRuleClosure(cmd, args[0])
			}

			switch {
			case kindSet:
				if !slices.Contains(showKinds, kind) {
					return fmt.Errorf("unknown kind %q; valid kinds: %s", kind, strings.Join(showKinds, ", "))
				}
				if len(args) != 1 {
					return fmt.Errorf("--kind %s requires exactly one positional argument (the ordinal or slug)", kind)
				}
				return dispatchShowKind(cmd, kind, args[0], section, sectionSet, inline, usage)
			case changedKind != "":
				if len(args) != 0 {
					return fmt.Errorf("--%s and a positional id are mutually exclusive: the flag's value is the id", changedKind)
				}
				return dispatchShowKind(cmd, changedKind, changedValue, section, sectionSet, inline, usage)
			default:
				if len(args) != 1 {
					return errors.New("show requires exactly one argument: a task id, a document id, or a kind flag (--task, --spec, --plan, --milestone, --project, --deliverable, --kind)")
				}
				return dispatchShowPositional(cmd, args[0], section, sectionSet, inline, usage, version, versionSet)
			}
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "generic kind flag, paired with the ordinal/slug positional: "+strings.Join(showKinds, "|"))
	completeFlagValues(cmd, "kind", showKinds)
	cmd.Flags().StringVar(&taskFlag, "task", "", "show a task by bare number (e.g. --task 12; equivalent to the bare number positional)")
	cmd.Flags().StringVar(&specFlag, "spec", "", "show a spec by number (e.g. --spec 15)")
	cmd.Flags().StringVar(&planFlag, "plan", "", "show a plan by number (e.g. --plan 7)")
	cmd.Flags().StringVar(&milestoneFlag, "milestone", "", "show a milestone by number (e.g. --milestone 2)")
	cmd.Flags().StringVar(&projectFlag, "project", "", "show a project's detail by id (e.g. --project worklode)")
	completeProjectFlag(cmd, "project")
	cmd.Flags().StringVar(&deliverableFlag, "deliverable", "", "show a deliverable by number (e.g. --deliverable 3)")
	cmd.Flags().StringVarP(&section, "section", "s", "", "print only this section (spec only), by anchor: sec-3, #sec-3, or just 3")
	cmd.Flags().BoolVarP(&pager, "pager", "p", false, pagerFlagUsage)
	cmd.Flags().BoolVar(&inline, "inline", false, "for a spec or rule: fold every effective amendment and supersession into the section or rule it acts on; ignored for tasks and projects")
	cmd.Flags().BoolVar(&usage, "usage", false, "for a task: include its token usage/cost (all history, own sessions only)")
	cmd.Flags().IntVar(&version, "version", 0, "show one version of a rule (WL-REQ-<n>)")
	cmd.Flags().BoolVar(&closure, "closure", false, "for a rule: list it with every rule reachable over refines and specDependsOn")
	// --project is the only way to reach a project through show: a positional
	// slug classifies as a document (classify, above), so the project
	// candidates belong on the flag rather than in the positional's union.
	cmd.RegisterFlagCompletionFunc("project", projectKeys)
	return cmd
}

// ordinalShapeError reports a kind flag's value failing its ordinal shape:
// flag values are bare ordinals, never shorthands, so the fix is either a bare
// ordinal on the flag or the full id positionally — "--spec WL-SPEC-6" is told
// to pass either "--spec 15" or the id "WL-SPEC-6" positionally. When value
// carries no recoverable ordinal the positional half of that suggestion would
// dangle, so the shorter form is emitted instead.
func ordinalShapeError(kind, value string) error {
	if ex := exampleOrdinal(value); ex != "<n>" {
		return fmt.Errorf("--%s takes a bare ordinal, not an id; pass either --%s %s or the id %s positionally", kind, kind, ex, value)
	}
	return fmt.Errorf("--%s takes a bare ordinal (e.g. --%s 15); %q is not one", kind, kind, value)
}

// exampleOrdinal best-effort extracts the ordinal component from a rejected
// flag value, for a concrete suggestion ("--spec 15" rather than "--spec
// <n>"): value often is a full typed id (typedID's grammar) whose <n>
// segment is exactly what the flag wanted. Falls back to a placeholder when
// value carries no recognizable ordinal.
func exampleOrdinal(value string) string {
	if m := typedID.FindStringSubmatch(value); m != nil {
		return m[3]
	}
	return "<n>"
}

// dispatchShowKind routes a resolved (kind, value) pair — from a --<kind>
// flag or from --kind <K> plus its positional — to the same routines the
// typed-id path (dispatchShowPositional) uses.
func dispatchShowKind(cmd *cobra.Command, kind, value, section string, sectionSet, inline, usage bool) error {
	if sectionSet && kind != "spec" {
		return errors.New("--section applies only to documents")
	}
	if usage && kind != "task" {
		return errors.New("--usage applies only to tasks")
	}
	// project has no shape entry: any non-empty string is a valid slug or id,
	// and its own arm checks that.
	if re, ok := showOrdinalShape[kind]; ok && !re.MatchString(value) {
		return ordinalShapeError(kind, value)
	}
	switch kind {
	case "task":
		return runTaskShow(cmd, value, usage)
	case "spec", "plan":
		return runDocShowByOrdinal(cmd, kind, value, section, inline)
	case "milestone":
		return runMilestoneShowByOrdinal(cmd, value)
	case "deliverable":
		return runDeliverableShowByOrdinal(cmd, value)
	case "project":
		if value == "" {
			return errors.New("--project needs a value")
		}
		return runProjectShow(cmd, value, defaultCostDays)
	default:
		return fmt.Errorf("unhandled kind %q", kind)
	}
}

// runDocShowByOrdinal resolves a --spec/--plan flag's bare ordinal to a doc
// ref and renders it through runDocShow. A flag can only ever mean this
// repo's own project, so there is no foreign-key tier to consider. When the
// project key is known (config project_key), the ref is built as the local
// <KEY>-SPEC-<n>/<KEY>-PLAN-<n> shorthand, which resolveDocRef resolves
// through its form 3 (and so kind-checks there). When the key is unknown
// there is no shorthand to build, so the ref falls back to the bare number
// form (form 2) — legitimate for a flag, where the equivalent positional
// shorthand (WL-SPEC-6) would instead get WL-REQ-199's tier-3 "unresolved"
// treatment for an unknown key. Either way expectedKind is passed through to
// runDocShow, which verifies it against the resolved document's kind — so a
// keyless --plan on a spec (or vice versa) still gets the KindMismatchError,
// not a silent wrong-kind render.
func runDocShowByOrdinal(cmd *cobra.Command, kind, value, section string, inline bool) error {
	cfg, err := loadConfig(cmd)
	if err != nil {
		return err
	}
	typ := strings.ToUpper(kind)
	ref := value
	if cfg.ProjectKey != "" {
		ref = fmt.Sprintf("%s-%s-%s", cfg.ProjectKey, typ, value)
	}
	return runDocShow(cmd, ref, section, typ, inline)
}

// runMilestoneShow fetches and renders one milestone by its full id (e.g.
// WL-MILE-2), shared between the classify-and-dispatch path
// (dispatchShowPositional) and the ordinal-flag path
// (runMilestoneShowByOrdinal).
func runMilestoneShow(cmd *cobra.Command, id string) error {
	c, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	d, raw, err := c.GetMilestone(cmd.Context(), id)
	if err != nil {
		return err
	}
	cli.RenamedNotice(cmd.ErrOrStderr(), id, d.ID)
	if jsonOut(cmd) {
		printRaw(cmd, raw)
		return nil
	}
	cli.MilestoneRender(cmd.OutOrStdout(), d)
	return nil
}

// runMilestoneShowByOrdinal resolves a --milestone flag's bare ordinal to a
// full id the same way runDocShowByOrdinal resolves --spec: a flag can
// only ever mean this repo's own project, so the id is built from the
// configured project key. Unlike a document, a milestone id has no bare-
// number fallback form to resolve through when the key is unknown — the id
// is either built here or not at all — so an unconfigured key is refused
// outright rather than silently taken as a doc-ref tier.
func runMilestoneShowByOrdinal(cmd *cobra.Command, value string) error {
	cfg, err := loadConfig(cmd)
	if err != nil {
		return err
	}
	if cfg.ProjectKey == "" {
		return errors.New("no project key configured; pass the full id (e.g. WL-MILE-2) positionally")
	}
	return runMilestoneShow(cmd, fmt.Sprintf("%s-MILE-%s", cfg.ProjectKey, value))
}

// runDeliverableShow fetches and renders one deliverable by its full id
// (e.g. WL-DEL-3), shared between the classify-and-dispatch path
// (dispatchShowPositional) and the ordinal-flag path
// (runDeliverableShowByOrdinal).
func runDeliverableShow(cmd *cobra.Command, id string) error {
	c, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	d, raw, err := c.GetDeliverable(cmd.Context(), id)
	if err != nil {
		return err
	}
	cli.RenamedNotice(cmd.ErrOrStderr(), id, d.ID)
	if jsonOut(cmd) {
		printRaw(cmd, raw)
		return nil
	}
	cli.DeliverableRender(cmd.OutOrStdout(), d)
	return nil
}

// runRuleShow renders one design rule by its ref (WL-REQ-12). When
// versionSet, it renders that past version (GET .../versions/{n}) instead of
// the rule's current one.
func runRuleShow(cmd *cobra.Command, ref string, version int, versionSet, inline bool) error {
	c, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	var (
		rule model.RuleDetail
		raw  []byte
	)
	if versionSet {
		rule.Rule, raw, err = c.GetRuleVersion(cmd.Context(), ref, version)
	} else {
		rule, raw, err = c.GetRuleDetail(cmd.Context(), ref)
	}
	if err != nil {
		return err
	}
	cli.RenamedNotice(cmd.ErrOrStderr(), ref, rule.Ref)
	if jsonOut(cmd) {
		printRaw(cmd, raw)
		return nil
	}
	cli.RuleDetailRender(cmd.OutOrStdout(), rule)
	if !inline {
		return nil
	}
	// The rule's in-force amendments, folded in beneath its text
	// (WL-REQ-165).
	blocks, pending, err := designdoc.NewInliner(cli.RuleFetcher(cmd.Context(), c)).RuleAmendments(&rule.Rule)
	if err != nil {
		return err
	}
	cli.RuleAmendmentsRender(cmd.OutOrStdout(), blocks, pending)
	return nil
}

// runRuleClosure renders a rule's context closure (WL-REQ-1367).
func runRuleClosure(cmd *cobra.Command, ref string) error {
	c, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	closure, raw, err := c.GetRuleClosure(cmd.Context(), ref)
	if err != nil {
		return err
	}
	if jsonOut(cmd) {
		printRaw(cmd, raw)
		return nil
	}
	cli.RuleClosureTable(cmd.OutOrStdout(), closure)
	return nil
}

// runDeliverableShowByOrdinal resolves a --deliverable flag's bare ordinal to
// a full id the same way runMilestoneShowByOrdinal resolves --milestone: a
// flag can only ever mean this repo's own project, so the id is built from
// the configured project key, and an unconfigured key is refused outright —
// a deliverable id has no bare-number fallback form to fall back to.
func runDeliverableShowByOrdinal(cmd *cobra.Command, value string) error {
	cfg, err := loadConfig(cmd)
	if err != nil {
		return err
	}
	if cfg.ProjectKey == "" {
		return errors.New("no project key configured; pass the full id (e.g. WL-DEL-3) positionally")
	}
	return runDeliverableShow(cmd, fmt.Sprintf("%s-DEL-%s", cfg.ProjectKey, value))
}

// dispatchShowPositional is the classify-and-dispatch path for a plain `lode
// show <id>` (no kind flags): unchanged from the original show.go behavior,
// plus the --section-applies-only-to-docs check the flag-routed path also
// enforces.
func dispatchShowPositional(cmd *cobra.Command, arg, section string, sectionSet, inline, usage bool, version int, versionSet bool) error {
	t := classify(arg)
	if sectionSet && t.Kind != targetDoc {
		return errors.New("--section applies only to documents")
	}
	if usage && t.Kind != targetTask {
		return errors.New("--usage applies only to tasks")
	}
	if versionSet && t.Kind != targetRule {
		return errors.New("--version applies only to rules")
	}
	switch t.Kind {
	case targetTask:
		return runTaskShow(cmd, arg, usage)
	case targetDoc:
		return runDocShow(cmd, arg, section, "", inline)
	case targetMilestone:
		return runMilestoneShow(cmd, arg)
	case targetDeliverable:
		return runDeliverableShow(cmd, arg)
	case targetRule:
		return runRuleShow(cmd, arg, version, versionSet, inline)
	case targetUnknownType:
		return fmt.Errorf(`unknown entity type %q in %s; known types: SPEC, ADR, PLAN, MILE, DEL, REQ, RULE, US (a task id has no type segment: WL-12)`, t.Type, arg)
	default:
		return fmt.Errorf("cannot tell what %s names; pass a task id (12, WL-12) or a document ref (WL-SPEC-77, a slug, a corpus path)", arg)
	}
}
