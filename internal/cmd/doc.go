package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// docKinds lists the valid --kind values for `lode doc add`, mirroring
// validDocKinds in internal/api/docs.go (the server re-checks; this catches a
// typo before the round trip).
var docKinds = []string{"spec", "plan"}

// docStatusValues is the closed set behind `lode doc list --status`: the
// live document statuses plus "all", the pseudo-status that also includes
// the terminal statuses (withdrawn, superseded, executed) the default listing
// hides. The statuses themselves come from ns.DesignDocStatuses,
// pinned to the docs.status CHECK constraint by internal/store.
var docStatusValues = append(slices.Clone(ns.DesignDocStatuses), "all")

// resolveDocID resolves a document reference to its id (WL-REQ-168): a
// positive integer is the id itself, taken without a round trip; anything
// else goes to GET /api/v1/docs/resolve. It is the one resolver both `lode
// doc <ref>`'s verbs and `lode task list`'s `--plan`/`--about` call, so the
// surfaces cannot disagree about what a ref names.
//
// The grammar itself is the server's (WL-358): exact slug match, the refusal
// of an ambiguous ref, the fallback to tombstoned documents that `lode doc
// undelete <slug>` needs, and — on a slug miss — the full WL-REQ-192 grammar
// `lode show` resolves, `<KEY>-<TYPE>-<n>` shorthand included. What is left
// here is the numeric shortcut, because an id needs no lookup to become an
// id, and naming the ref in the 404: the server's "not found" says nothing
// about what was tried.
func resolveDocID(ctx context.Context, c *cli.Client, ref string) (int64, error) {
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil && id > 0 {
		return id, nil
	}
	d, err := c.ResolveDoc(ctx, ref)
	if err != nil {
		var cerr *cli.ClientError
		if errors.As(err, &cerr) {
			// A refusal about this ref: 404 says nothing about what was
			// tried, and the ambiguity message already names it.
			if cerr.Status == http.StatusNotFound {
				return 0, fmt.Errorf("no document found for %q (an id, slug, number, path, or <KEY>-<TYPE>-<n> shorthand)", ref)
			}
			return 0, err
		}
		return 0, fmt.Errorf("resolve document %q: %w", ref, err)
	}
	return d.ID, nil
}

func newDocCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "doc",
		Short: "Create and inspect design documents: specs and plans",
	}
	cmd.AddCommand(
		newDocAddCmd(),
		newDocListCmd(),
		newDocShowCmd(),
		newDocVersionsCmd(),
		newDocReferrersCmd(),
		newDocSectionsCmd(),
		newDocEditCmd(),
		newDocLinkCmd(),
		newDocUnlinkCmd(),
		newDocAcceptCmd(),
		newDocSubmitCmd(),
		newDocReviseCmd(),
		newDocWithdrawCmd(),
		newDocNoteCmd(),
		newDocLintCmd(),
		newDocResolveCmd(),
		newDocImportCmd(),
		newDocTodoCmd(),
		newDocProgressCmd(),
		newDocDeleteCmd(),
		newDocUndeleteCmd(),
		newDocTransferCmd(),
		newDocReviewersCmd(),
		newDocSetCmd(),
		newDeriveCmd("doc"),
		newRenameCmd("doc"),
	)
	return cmd
}

// renumberAnchors is `--update-section-anchors`: rewrite the body's section
// numbers and {#sec-N} anchors from the heading structure, so an inserted or
// moved section does not leave the author fixing every number below it by
// hand. The rewrite is designdoc.Renumber's; this only feeds it the body and
// hands back what it rendered.
//
// It is an opt-in on the write path on purpose. `lode doc lint` is the
// advisory side — it tells you the anchors disagree — and this is the side
// that fixes them, only when asked. A write that silently rewrote an author's
// numbering would be the wrong default for a corpus where a section number is
// an address other documents pin (WL-REQ-165).
func renumberAnchors(body string) (string, error) {
	doc, err := designdoc.Parse([]byte(body))
	if err != nil {
		return "", err
	}
	if err := designdoc.Renumber(doc, designdoc.DepthLimit); err != nil {
		return "", fmt.Errorf("--update-section-anchors: %w", err)
	}
	return string(doc.Bytes()), nil
}

func newDocAddCmd() *cobra.Command {
	var scope scopeFlags
	var kind, slug, owner, file string
	var number int
	var updateAnchors bool
	cmd := &cobra.Command{
		Use:         "add",
		Annotations: remote(),
		Short:       "Create a document (spec or plan) in draft",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !slices.Contains(docKinds, kind) {
				return fmt.Errorf("unknown kind %q; valid kinds: %s", kind, strings.Join(docKinds, ", "))
			}
			body, err := readBodyFile(cmd, file)
			if err != nil {
				return err
			}
			// Always safe here: a document being created has published no
			// anchor for anyone to have pinned yet.
			if updateAnchors {
				if body, err = renumberAnchors(body); err != nil {
					return err
				}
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
			// The task this document is being written under (WL-REQ-177). Empty
			// outside a bound worktree, which records no authoring task
			// rather than refusing the create — a human in the cockpit and an
			// agent working ad hoc both author documents legitimately.
			d, raw, err := c.CreateDoc(cmd.Context(), model.CreateDocInput{
				Project: sc.Project, Kind: kind, Number: number, Slug: slug, Body: model.Markdown(body), Owner: owner,
				GeneratedByTask: currentTaskID(cmd.Context()),
			})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.DocTable(cmd.OutOrStdout(), []model.Doc{d})
			for _, w := range d.Warnings {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
			}
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "project id")
	cmd.Flags().StringVar(&kind, "kind", "", "document kind: spec or plan (required)")
	completeFlagValues(cmd, "kind", docKinds)
	cmd.Flags().StringVar(&slug, "slug", "", "document slug (required)")
	cmd.Flags().IntVar(&number, "number", 0,
		"corpus number (omit to auto-assign the next free one; an explicit value is a rare reservation)")
	cmd.Flags().StringVar(&owner, "owner", "", "actor id to own the document (default: yourself)")
	cmd.Flags().StringVar(&file, "file", "", `markdown source file, optionally opening with a header ("-" for stdin) (required)`)
	pathFlag(cmd, "file", true)
	cmd.Flags().BoolVar(&updateAnchors, "update-section-anchors", false,
		"rewrite the body's section numbers and {#sec-N} anchors to agree with the heading structure")
	cmd.MarkFlagRequired("kind")
	cmd.MarkFlagRequired("slug")
	cmd.MarkFlagRequired("file")
	return cmd
}

func newDocListCmd() *cobra.Command {
	var scope scopeFlags
	var kind, status, owner, olderThan string
	var needsPlanning, needsExecution, bareSuperseded, unresolved, deleted, hasNotes bool
	cmd := &cobra.Command{
		Use:         "list",
		Annotations: remote(),
		Short:       "List documents: specs and plans",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Ahead of the client: a contradicting selector is an error
			// whatever the server would say, and refusing it here costs no
			// round trip.
			if err := checkDocSelectors(kind, status, needsPlanning, needsExecution, bareSuperseded, unresolved); err != nil {
				return err
			}
			olderThanDays, err := parseDayDuration(olderThan)
			if err != nil {
				return err
			}
			if olderThanDays > 0 && !unresolved {
				return errors.New("--older-than applies to --unresolved only (WL-REQ-1663)")
			}
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			resp, raw, err := c.ListDocs(cmd.Context(), model.DocListParams{
				Project: sc.Project, Kind: kind, Status: status, Owner: owner,
				NeedsPlanning: needsPlanning, NeedsExecution: needsExecution, BareSuperseded: bareSuperseded,
				Unresolved: unresolved, OlderThanDays: olderThanDays,
				Deleted: deleted, HasNotes: hasNotes, HideTerminal: status == "",
			})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			switch {
			case needsPlanning:
				cli.DocPlanningTable(cmd.OutOrStdout(), resp.Docs, resp.PlanningGaps)
			case bareSuperseded:
				cli.BareRulesTable(cmd.OutOrStdout(), resp.BareRules)
			case unresolved:
				cli.DocUnresolvedTable(cmd.OutOrStdout(), resp.Docs)
			default:
				cli.DocTable(cmd.OutOrStdout(), resp.Docs)
			}
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "filter by project id")
	cmd.Flags().StringVar(&kind, "kind", "", "filter by kind: spec, plan")
	cmd.Flags().StringVar(&status, "status", "",
		"filter by status: "+strings.Join(ns.DesignDocStatuses, ", ")+", or all to include withdrawn, superseded and executed documents")
	completeFlagValues(cmd, "kind", docKinds)
	completeFlagValues(cmd, "status", docStatusValues)
	cmd.Flags().StringVar(&owner, "owner", "", "filter by owning actor")
	cmd.Flags().BoolVar(&needsPlanning, "needs-planning", false,
		"accepted specs with a section no accepted plan covers")
	cmd.Flags().BoolVar(&needsExecution, "needs-execution", false,
		"accepted plans whose task set has an open task")
	cmd.Flags().BoolVar(&bareSuperseded, "bare-superseded", false,
		"withdrawn rules no rule supersedes")
	cmd.Flags().BoolVar(&unresolved, "unresolved", false,
		"accepted specs and plans nothing has executed (WL-REQ-1663)")
	cmd.Flags().StringVar(&olderThan, "older-than", "",
		`with --unresolved, only those untouched for at least this long, in days ("30d")`)
	cmd.Flags().BoolVar(&deleted, "deleted", false,
		"list deleted documents instead of live ones (WL-REQ-117)")
	cmd.Flags().BoolVar(&hasNotes, "has-notes", false,
		"only documents carrying an anchored note (WL-REQ-1667)")
	cmd.MarkFlagsMutuallyExclusive("needs-planning", "needs-execution", "bare-superseded", "unresolved")
	return cmd
}

// parseDayDuration reads `--older-than`: a whole number of days, with or
// without the "d" suffix ("30d", "30"). Days rather than time.ParseDuration's
// units because WL-REQ-170's clock counts in days and "720h" is nobody's way of
// saying a month. "" is no bound, and returns 0.
func parseDayDuration(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	days, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
	if err != nil || days < 0 {
		return 0, fmt.Errorf(`--older-than %q: want a whole number of days, like "30d"`, s)
	}
	return days, nil
}

// checkDocSelectors refuses a --kind or --status that contradicts one of the
// derived selectors (WL-REQ-186, WL-RULE-196; WL-REQ-170): each implies a status, and
// needs-planning, needs-execution and bare-superseded each imply a single
// kind (bare-superseded is spec: a plan carries no sections, WL-REQ-167 rule 2)
// while unresolved implies spec or plan. A contradicting restatement would make the
// conjunction always empty, which would read as "nothing to plan"; only a
// contradiction is refused, restating the implied value is fine. The server
// enforces the same rule for clients that are not this one; the mutual
// exclusion of the three selectors themselves is cobra's, declared on the
// command.
//
// --status all names no status (it widens the listing to terminal documents on
// top of whatever status filter would otherwise apply), so
// it is treated the same as an absent --status here — never a contradiction.
func checkDocSelectors(kind, status string, needsPlanning, needsExecution, bareSuperseded, unresolved bool) error {
	if status == "all" {
		status = ""
	}
	for _, c := range []struct {
		on       bool
		flag     string
		status   string
		kindOK   func(string) bool
		kindWant string
	}{
		{needsPlanning, "--needs-planning", "accepted", func(k string) bool { return k == "spec" }, "spec"},
		{needsExecution, "--needs-execution", "accepted", func(k string) bool { return k == "plan" }, "plan"},
		{bareSuperseded, "--bare-superseded", "superseded",
			func(k string) bool { return k == "spec" }, "spec"},
		{unresolved, "--unresolved", "accepted",
			func(k string) bool { return k == "spec" || k == "plan" }, "spec or plan"},
	} {
		if !c.on {
			continue
		}
		if kind != "" && !c.kindOK(kind) {
			return fmt.Errorf("%s implies --kind %s; drop --kind or pass %s", c.flag, c.kindWant, c.kindWant)
		}
		if status != "" && status != c.status {
			return fmt.Errorf("%s implies --status %s; drop --status or pass %s", c.flag, c.status, c.status)
		}
	}
	return nil
}

// lintDocFile collects every finding for one parsed file. The anchor lint and
// the depth gate are the store's own accept-time checks (designdoc.LintAnchors
// and designdoc.DepthViolations), reused rather than restated. The rest of the
// accept-time diff needs a prior version, which a file on disk does not have.
//
// The depth limit is server configuration (WL-REQ-165) and no server is involved
// here, so this checks the compiled default and says so: it is advisory
// pre-flight, and the server it posts to is the authority.
func lintDocFile(doc *designdoc.Document) []string {
	findings := designdoc.LintAnchors(doc)
	for _, v := range designdoc.DepthViolations(doc, designdoc.DepthLimit) {
		findings = append(findings, fmt.Sprintf(
			"%s; checked against the default limit of %d, and the server's configured limit is the authority",
			v, designdoc.DepthLimit))
	}
	if isPlanFile(doc) && !designdoc.IsCoverageOnlyPlan(doc) {
		if _, err := designdoc.PlanTasks(doc); err != nil {
			findings = append(findings, err.Error())
		}
		findings = append(findings, designdoc.UncountedTaskHeadings(doc)...)
	}
	return findings
}

// isPlanFile reports whether the file identifies itself as a plan. There is no
// server round trip here, so the frontmatter is the only evidence: an explicit
// `kind: plan`, or one of the keys only a plan carries — `covers`/`implements`
// (WL-RULE-202) and the plan-ordering `blocks`/`blockedBy` (WL-REQ-164). A file that
// says nothing is not treated as a plan: skipping the plan-task check is
// better than guessing one onto a spec whose "## Tasks" heading is prose.
func isPlanFile(doc *designdoc.Document) bool {
	fm := doc.Frontmatter
	if fm == nil {
		return false
	}
	return fm.Kind == "plan" || len(fm.CoverageEntries()) > 0 ||
		len(fm.Blocks) > 0 || len(fm.BlockedBy) > 0
}

// newDocLintCmd is `lode doc lint` (WL-REQ-306 renamed `doc anchors`
// to this name; WL-REQ-180 independently gave the same name to the corpus-wide
// check below — the two land here as one command, dispatched on whether a
// file argument is given, rather than colliding).
//
// With a file argument, it is the author's local pre-accept lint (WL-REQ-182): it parses a markdown file and reports every anchor defect the
// backbone would refuse — duplicate anchors, an anchor disagreeing with its
// heading number, and a section deeper than designdoc.DepthLimit — plus, for
// a plan, the errors designdoc.PlanTasks reports. No server is involved, so
// it runs on a file that has never been posted.
//
// With no argument, it reports the dangling frontmatter references already
// stored in the backbone — a reference that resolved to nothing
// (store.LintDocs' "unresolved"), or one that resolved but names an anchor
// its target document does not have ("missing-anchor"). Both are stored
// deliberately — a later document can still repoint an unresolved one — so
// this changes nothing; only its exit code says whether the project's corpus
// is clean, matching the file-based mode's own convention.
func newDocLintCmd() *cobra.Command {
	var scope scopeFlags
	cmd := &cobra.Command{
		Use:         "lint [file]",
		Annotations: localUnless("no file argument, or - for stdin"),
		Short:       "Lint a file's anchors and task definitions (- for stdin), or the corpus's dangling references",
		Args:        cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				return runDocLintFile(cmd, args[0])
			}
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			findings, raw, err := c.LintDocs(cmd.Context(), sc.Project)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
			} else {
				cli.DocLintTable(cmd.OutOrStdout(), findings)
			}
			if len(findings) > 0 {
				return fmt.Errorf("%d dangling reference(s)", len(findings))
			}
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "filter by project id")
	return cmd
}

// newDocResolveCmd is `lode doc resolve`: the admin repair for plan covers
// entries stored in to_external before their target had rules (WL-903).
func newDocResolveCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "resolve",
		Annotations: remote(),
		Short:       "Re-resolve every plan's unresolved covers entries to rules",
		Long: `Re-resolve every plan's covers entries that are stored unresolved
(to_external) because their target had no rules when the plan was written.
An entry that now names requirements is replaced by its plan -> rule edges;
the rest stay as they are and are listed with the reason. Running it again
changes nothing. A write that mints a document's rules already does this
for entries naming that document, so this is for rows stranded before that.
Admin only.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			resp, raw, err := c.ResolveExternalCovers(cmd.Context())
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.CoversResolveTable(cmd.OutOrStdout(), resp)
			return nil
		},
	}
}

// runDocLintFile is `lode doc lint <file>`, the local pre-accept lint newDocLintCmd
// documents.
func runDocLintFile(cmd *cobra.Command, path string) error {
	src, err := resolveBody("", path, cmd.InOrStdin())
	if err != nil {
		return err
	}
	doc, err := designdoc.Parse([]byte(src))
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	findings := lintDocFile(doc)
	out := cmd.OutOrStdout()
	if jsonOut(cmd) {
		if findings == nil {
			findings = []string{}
		}
		return json.NewEncoder(out).Encode(docLintFileReport{
			File: path, Plan: isPlanFile(doc), Findings: findings,
		})
	}
	if len(findings) == 0 {
		fmt.Fprintf(out, "%s: no problems\n", path)
		return nil
	}
	for _, f := range findings {
		fmt.Fprintf(out, "%s: %s\n", path, f)
	}
	return fmt.Errorf("%s: %d problem(s)", path, len(findings))
}

// docLintFileReport is `lode doc lint <file> --json`'s stdout contract.
// Findings is empty when the file is clean; Plan says whether the plan-task
// check ran.
type docLintFileReport struct {
	File     string   `json:"file"`
	Plan     bool     `json:"plan"`
	Findings []string `json:"findings"`
}

// newDocShowCmd reads back one document: body, sections, and edges. WL-REQ-305
// (L7) requires every entity to keep its own typed "show", superseding
// WL-REQ-192's rule that "show" stay exclusive to `lode show`.
//
// The split with `lode show` is settled (WL-129): both read the backbone,
// and a slug names the same document in either. `lode show` is the rendered
// read — human ref forms (shorthand, number, slug, path), body text out —
// while `doc show` is the structural read: id or slug in, the full DocDetail
// (frontmatter-derived fields, sections, edges) out, and the only reader
// for plans. Neither is an alias of the other because they answer different
// questions about the same row.
func newDocShowCmd() *cobra.Command {
	var version int
	var editable bool
	var anchors, out string
	cmd := &cobra.Command{
		Use:               "show <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "Show a document: its body, sections, and edges",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			if version != 0 {
				v, raw, err := c.GetDocVersion(cmd.Context(), id, version)
				if err != nil {
					return err
				}
				if jsonOut(cmd) {
					printRaw(cmd, raw)
					return nil
				}
				d, _, err := c.GetDoc(cmd.Context(), id)
				if err != nil {
					return err
				}
				cli.DocVersionRender(cmd.OutOrStdout(), v, d.Version)
				return nil
			}
			d, raw, err := c.GetDoc(cmd.Context(), id)
			if err != nil {
				return err
			}
			if editable {
				cli.DocEditableRender(cmd.OutOrStdout(), d)
				return nil
			}
			if anchors != "" {
				return writeAnchored(cmd, d, anchors, out)
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.DocDetailRender(cmd.OutOrStdout(), d)
			return nil
		},
	}
	cmd.Flags().IntVar(&version, "version", 0, "get a specific past version instead of the current one (WL-REQ-166)")
	cmd.Flags().BoolVar(&editable, "editable", false, "print only the body, each rule's heading naming it ({#sec-3 rule=WL-REQ-12}), to edit and feed back to doc edit or doc revise --file (WL-REQ-1680)")
	cmd.Flags().StringVar(&anchors, "anchors", "", "write the body as the server returns it (to --out or stdout) and a line-to-byte sidecar to this file, for lode review exec (WL-REQ-1776)")
	pathFlag(cmd, "anchors", false)
	cmd.Flags().StringVar(&out, "out", "", "with --anchors: write the body to this file instead of stdout")
	pathFlag(cmd, "out", false)
	cmd.MarkFlagsMutuallyExclusive("version", "editable", "anchors")
	return cmd
}

// writeAnchored writes d's body byte-for-byte to out (stdout when empty) and
// the sidecar to anchors.
func writeAnchored(cmd *cobra.Command, d model.DocDetail, anchors, out string) error {
	side, err := json.MarshalIndent(designdoc.AnchorSidecar{
		Doc: d.ID, Version: d.Version, Lines: designdoc.AnchorRuns(string(d.Body), d.Sections),
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(anchors, append(side, '\n'), 0o644); err != nil {
		return err
	}
	if out == "" {
		_, err = io.WriteString(cmd.OutOrStdout(), string(d.Body))
		return err
	}
	return os.WriteFile(out, []byte(d.Body), 0o644)
}

// newDocVersionsCmd lists a document's version history (WL-REQ-164): its
// current version and every one it has superseded, newest first.
func newDocVersionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "versions <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "List a document's version history",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			versions, raw, err := c.ListDocVersions(cmd.Context(), id)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.DocVersionsTable(cmd.OutOrStdout(), versions)
			return nil
		},
	}
	return cmd
}

// newDocReferrersCmd is `lode doc referrers <ref>#sec-N` (WL-REQ-171): the
// open work pointing at one section — an accepted document whose text names
// it, a rule that amends or supersedes its rule, and the claimed, unfinished
// tasks of the plans that cover it. It is
// what a fixer reads before patching accepted text, and the same query the
// WL-REQ-171 patch gate runs.
//
// The fragment is required. A referrer is a fact about one section, so a
// whole-document ref has no answer rather than a broader one.
func newDocReferrersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "referrers <ref>#sec-N",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "List the open work pointing at one section of a document",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, anchor := designdoc.SplitFragment(args[0])
			if anchor == "" {
				return fmt.Errorf("%q names no section: a referrer is a fact about one section, so name it (<ref>#sec-N)", args[0])
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, ref)
			if err != nil {
				return err
			}
			refs, raw, err := c.DocSectionReferrers(cmd.Context(), id, anchor)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.DocReferrersTable(cmd.OutOrStdout(), refs.Referrers)
			return nil
		},
	}
	return cmd
}

// newDocSectionsCmd is `lode doc sections [number]` (L6: a named view is a
// noun): the cross-corpus section listing that `scripts/secindex.py` used to
// write into docs/specs/index.yaml before the file corpus went away
// (WL-REQ-189). `lode doc show` answers for one document; this answers across
// the corpus.
//
// With no argument it lists every section in scope — the project's own by
// default, every project with `--project=`. With one it answers "which
// document defines §N of anything", matching a section number ("8.2") or an
// anchor ("sec-8.2").
//
// This is the listing half of WL-REQ-189. A wider view (`--with-drafts`,
// `--show-dropped`, and a footer summarising the sections superseded) is
// unimplemented, so every section of every live document is listed, whatever its status.
func newDocSectionsCmd() *cobra.Command {
	var scope scopeFlags
	cmd := &cobra.Command{
		Use:         "sections [number]",
		Annotations: remote(),
		Short:       "List document sections across the corpus",
		Args:        cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var number string
			if len(args) == 1 {
				number = args[0]
			}
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			rows, raw, err := c.ListCorpusSections(cmd.Context(), sc.Project, number)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.DocSectionsTable(cmd.OutOrStdout(), rows)
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "filter by project id")
	return cmd
}

// newDocEditCmd is `lode doc edit <ref>`: one verb over two writes, chosen by
// what the document is. A draft or a plan is replaced in place; an accepted
// spec goes through WL-REQ-171's in-place amendment, which the server
// gates mechanically. Nothing here re-checks those gates — a refusal
// is the server's message, verbatim — so the CLI cannot drift from the rule.
//
// --if-version is the same compare-and-swap on both writes: the version the
// caller read, which the server compares against the locked row before it
// overwrites anything. Without it the edit overwrites unconditionally, which
// is what every caller before it did — two writers racing on one body then
// lose the first one's work silently.
func newDocEditCmd() *cobra.Command {
	var file, note, title, issued string
	var substantive, updateAnchors bool
	var ifVersion int
	cmd := &cobra.Command{
		Use:               "edit <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "Replace a document's body (a draft or plan in place, an accepted spec as an amendment) or set its title and issued date",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			setTitle, setIssued := cmd.Flags().Changed("title"), cmd.Flags().Changed("issued")
			if file == "" && !setTitle && !setIssued {
				return errors.New("nothing to edit: pass --file, --title or --issued")
			}
			var body string
			if file != "" {
				var err error
				if body, err = readBodyFile(cmd, file); err != nil {
					return err
				}
				if doc, err := designdoc.Parse([]byte(body)); err == nil && doc.Frontmatter != nil {
					return errors.New("headers are accepted only by lode doc add and lode doc import (WL-REQ-168): " +
						"set the title and issued date with --title and --issued, and edges with lode doc link")
				}
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			if file == "" {
				return setDocColumns(cmd, c, id, setTitle, title, setIssued, issued)
			}
			// The kind and status decide the endpoint, so they are read
			// before the write rather than guessed from the ref.
			detail, _, err := c.GetDoc(cmd.Context(), id)
			if err != nil {
				return err
			}
			// WL-REQ-167 freezes a published anchor, so renumbering one is the
			// one thing this flag must not do. Refusing is the whole of the
			// support for an accepted document: there is no safe subset to
			// renumber, and a silent rewrite would break every inbound
			// reference. Insert with a letter suffix (WL-REQ-165) instead.
			if updateAnchors {
				if detail.Status == "accepted" || detail.Status == "superseded" {
					return fmt.Errorf("--update-section-anchors: %s is %s, and WL-RULE-201 freezes a published anchor; insert a lettered section (2.1a) instead",
						args[0], detail.Status)
				}
				if body, err = renumberAnchors(body); err != nil {
					return err
				}
			}
			// A draft or a plan carries no accepted text to amend, so
			// --substantive and --note have nothing to describe here and are
			// ignored: one `lode doc edit --note ...` in a script stays
			// correct on both sides of the document's acceptance.
			if detail.Kind == "plan" || detail.Status != "accepted" {
				d, raw, err := c.UpdateDocBody(cmd.Context(), id,
					model.UpdateDocBodyInput{Body: model.Markdown(body), IfVersion: ifVersion})
				if err != nil {
					return err
				}
				for _, w := range d.Warnings {
					fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
				}
				if setTitle || setIssued {
					return setDocColumns(cmd, c, id, setTitle, title, setIssued, issued)
				}
				if jsonOut(cmd) {
					printRaw(cmd, raw)
					return nil
				}
				cli.DocTable(cmd.OutOrStdout(), []model.Doc{d})
				return nil
			}
			res, raw, err := c.PatchDoc(cmd.Context(), id, model.PatchDocInput{
				Body: model.Markdown(body), Substantive: substantive, Note: model.Markdown(note),
				Task: currentTaskID(cmd.Context()), Session: currentSessionID(cmd.Context()),
				IfVersion: ifVersion,
			})
			if err != nil {
				return err
			}
			if setTitle || setIssued {
				return setDocColumns(cmd, c, id, setTitle, title, setIssued, issued)
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.DocPatchRender(cmd.OutOrStdout(), res.Doc, res.Patch, detail.Reviewers)
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", `markdown source file with no header ("-" for stdin)`)
	pathFlag(cmd, "file", true)
	cmd.Flags().StringVar(&title, "title", "", "set the document's title")
	cmd.Flags().StringVar(&issued, "issued", "", "set the document's issued date (YYYY-MM-DD)")
	cmd.Flags().BoolVar(&substantive, "substantive", false,
		"amending an accepted spec: the change is substantive, so its reviewers are asked again (WL-REQ-171)")
	cmd.Flags().StringVar(&note, "note", "",
		"amending an accepted spec: what changed and why, required unless --substantive")
	cmd.Flags().IntVar(&ifVersion, "if-version", 0,
		"only write if the document is still at this version, the one `doc show` reported (compare-and-swap)")
	cmd.Flags().BoolVar(&updateAnchors, "update-section-anchors", false,
		"rewrite the body's section numbers and {#sec-N} anchors to agree with the heading structure (refused on an accepted document)")
	return cmd
}

// setDocColumns is `lode doc edit --title/--issued`: PATCH /api/v1/docs/{id}
// with the fields named, which the body no longer states (WL-REQ-168).
func setDocColumns(cmd *cobra.Command, c *cli.Client, id int64, setTitle bool, title string, setIssued bool, issued string) error {
	var in model.DocColumnsInput
	if setTitle {
		in.Title = (*model.Markdown)(&title)
	}
	if setIssued {
		in.Issued = &issued
	}
	d, raw, err := c.SetDocColumns(cmd.Context(), id, in)
	if err != nil {
		return err
	}
	if jsonOut(cmd) {
		printRaw(cmd, raw)
		return nil
	}
	cli.DocTable(cmd.OutOrStdout(), []model.Doc{d.Doc})
	return nil
}

// docEdgeFlags are the relation flags `lode doc link` and `lode doc unlink`
// take, each naming the target ref, mapped to the stored edge type
// (WL-REQ-1288).
var docEdgeFlags = []struct{ flag, typ, usage string }{
	{"covers", "covers", "the plan covers this spec section (ref#sec-N) or spec"},
	{"defers", "defers", "the plan defers this spec section (ref#sec-N) to --owner"},
	{"requires", "requires", "the document requires this document or section"},
	{"derived-from", "wasDerivedFrom", "the document was derived from this document"},
	{"blocked-by", "blockedBy", "the plan is blocked by this plan"},
}

func newDocLinkCmd() *cobra.Command {
	return newDocEdgeCmd("link <ref>", "Add an edge to a document (a plan's next version, a draft in place, an accepted spec on its candidate revision)",
		(*cli.Client).LinkDocEdge)
}

func newDocUnlinkCmd() *cobra.Command {
	return newDocEdgeCmd("unlink <ref>", "Remove an edge from a document, routed as lode doc link routes it",
		(*cli.Client).UnlinkDocEdge)
}

// newDocEdgeCmd builds `lode doc link` and `lode doc unlink`: one relation
// flag names the edge's type and target, and the server decides where the
// write lands (WL-REQ-164).
func newDocEdgeCmd(use, short string,
	write func(*cli.Client, context.Context, int64, model.DocEdgeInput) (model.DocDetail, []byte, error)) *cobra.Command {
	targets := make([]string, len(docEdgeFlags))
	var in model.DocEdgeInput
	cmd := &cobra.Command{
		Use:               use,
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             short,
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in.Type, in.To = "", ""
			var names []string
			for i, f := range docEdgeFlags {
				names = append(names, "--"+f.flag)
				if cmd.Flags().Changed(f.flag) {
					in.Type, in.To = f.typ, targets[i]
				}
			}
			if in.Type == "" {
				return fmt.Errorf("name the edge: pass one of %s", strings.Join(names, ", "))
			}
			if in.Owner != "" && in.Type != "defers" {
				return errors.New("--owner goes with --defers")
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			d, raw, err := write(c, cmd.Context(), id, in)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.DocTable(cmd.OutOrStdout(), []model.Doc{d.Doc})
			return nil
		},
	}
	var names []string
	for i, f := range docEdgeFlags {
		cmd.Flags().StringVar(&targets[i], f.flag, "", f.usage)
		names = append(names, f.flag)
	}
	cmd.MarkFlagsMutuallyExclusive(names...)
	cmd.Flags().StringVar(&in.FromAnchor, "from-anchor", "", "the section of this document the edge leaves from (sec-N)")
	cmd.Flags().StringVar(&in.Owner, "owner", "", "with --defers: the document the section is deferred to")
	return cmd
}

// newDocNoteCmd is `lode doc note <ref>#sec-N` (WL-REQ-171): leave one anchored
// remark on a section. It blocks nothing, settles nothing, and needs no reply
// — the note is read by whoever next renders that section, and the document
// goes on exactly as it was.
//
// The anchor comes from the ref's fragment rather than from a flag, because a
// note without a section is not a note: making the anchor part of the thing
// being named is what keeps that true at the call site. `#sec-8.5`, `#8.5`
// and `sec-8.5` all name the same section, the same spellings `lode show
// --section` takes.
//
// The task and session are read off the worktree the command runs in, the way
// `lode doc add` reads its authoring task; outside a worktree the note is
// still left, attributed to the actor alone.
func newDocNoteCmd() *cobra.Command {
	var body, bodyFile string
	cmd := &cobra.Command{
		Use:               "note <ref>#sec-N",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "Leave an anchored, non-blocking note on a document section",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, anchor := designdoc.SplitFragment(args[0])
			if anchor == "" {
				return fmt.Errorf("a note needs the section it is about: pass %s#sec-N (WL-REQ-1667)", args[0])
			}
			text, err := resolveBody(body, bodyFile, cmd.InOrStdin())
			if err != nil {
				return err
			}
			if strings.TrimSpace(text) == "" {
				return errors.New("a note needs something said: pass --body or --body-file")
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, ref)
			if err != nil {
				return err
			}
			n, raw, err := c.AddDocNote(cmd.Context(), id, model.AddDocNoteInput{
				Anchor: cli.NormalizeSection(anchor), Body: model.Markdown(text),
				Task: currentTaskID(cmd.Context()), Session: currentSessionID(cmd.Context()),
			})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			d, _, err := c.GetDoc(cmd.Context(), id)
			if err != nil {
				return err
			}
			cli.DocNoteRender(cmd.OutOrStdout(), d.Doc, n)
			return nil
		},
	}
	cmd.Flags().StringVar(&body, "body", "", "the note")
	cmd.Flags().StringVar(&bodyFile, "body-file", "",
		`read the note from a file ("-" for stdin), instead of --body`)
	pathFlag(cmd, "body-file", true)
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	return cmd
}

func newDocAcceptCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "accept <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "Accept a document (draft -> accepted, or a plan again to mint what it declares); only the owner may accept it",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			d, raw, err := c.AcceptDoc(cmd.Context(), id)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "accepted doc %d: status %s\n", d.ID, d.Status)
			if len(d.Tasks) > 0 {
				ids := make([]string, len(d.Tasks))
				for i, task := range d.Tasks {
					ids[i] = task.ID
				}
				fmt.Fprintf(cmd.OutOrStdout(), "minted tasks: %s\n", strings.Join(ids, ", "))
			}
			return nil
		},
	}
	return cmd
}

// newDocSubmitCmd puts a document up for review. Submission is an event, not a
// status (WL-REQ-170): the document does not move, and what the event means —
// minting a review task, say — is the doc-lifecycle watcher's to decide.
func newDocSubmitCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "submit <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "Submit a document for review (records a review event; the document's status does not change)",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			d, raw, err := c.SubmitDoc(cmd.Context(), id)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "submitted doc %d for review\n", d.ID)
			return nil
		},
	}
	return cmd
}

// newDocWithdrawCmd is `lode doc withdraw` (WL-REQ-170): the close verb that
// makes full resolution reachable. An accepted or stale document that will
// not be executed and that nothing replaces leaves the corpus here, with a
// justification on the event.
//
// Distinct from `lode doc delete`, which hides a row that should not have
// existed (WL-REQ-117). A withdrawal is a decision about work that was agreed and
// then abandoned: the document stays readable and keeps its number.
func newDocWithdrawCmd() *cobra.Command {
	var justification string
	cmd := &cobra.Command{
		Use:               "withdraw <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "Withdraw an accepted or stale document that will not be executed",
		Long: "Withdraw a document. It stays readable and keeps its corpus number;\n" +
			"its status becomes withdrawn, so it leaves the unresolved set\n" +
			"`lode doc list --unresolved` reports. A draft cannot be withdrawn:\n" +
			"remove it with `lode doc delete`. A superseded document is already\n" +
			"resolved.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			d, raw, err := c.WithdrawDoc(cmd.Context(), id, justification)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "withdrew %s: %s\n", cmp.Or(cli.DocRef(d), d.Slug), d.Title)
			return nil
		},
	}
	cmd.Flags().StringVar(&justification, "justification", "",
		"why this document will not be executed (recorded on the doc.withdrawn event)")
	cmd.MarkFlagRequired("justification")
	return cmd
}

// newDocDeleteCmd is `lode doc delete` (WL-REQ-117): tombstone a document that
// should not have existed — a wrong corpus number, a duplicate import. The
// row and its events survive; only the ways of finding it stop. Whether the
// justification is required depends on the instance environment and is the
// server's call (WL-REQ-117), so nothing is validated or prompted for here.
func newDocDeleteCmd() *cobra.Command {
	var justification string
	cmd := &cobra.Command{
		Use:               "delete <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "Delete a document: hide a row that should not have existed",
		Long: "Delete a document. The row is tombstoned, not removed: its events stay\n" +
			"in the log, references to it still resolve, and `lode doc undelete`\n" +
			"restores it. A prod instance refuses a delete carrying no\n" +
			"--justification.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			d, raw, err := c.DeleteDoc(cmd.Context(), id, justification)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "deleted %s: %s\n", cmp.Or(cli.DocRef(d), d.Slug), d.Title)
			if d.Tombstone != nil && d.Tombstone.Justification != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "reason: %s\n", d.Tombstone.Justification)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&justification, "justification", "",
		"why this document should not have existed (required on a prod instance)")
	return cmd
}

// newDocUndeleteCmd clears a document's tombstone. No justification on either
// instance — only hiding a record is worth making someone stop and type
// (WL-REQ-117).
func newDocUndeleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "undelete <ref>",
		Annotations:       remote(),
		ValidArgsFunction: deletedDocRefAt(0),
		Short:             "Restore a deleted document, clearing its tombstone",
		Long: "Restore a deleted document. A slug resolves here even though the\n" +
			"document has left every live list, because the lookup falls back to\n" +
			"the tombstoned ones; `lode doc list --deleted` shows what is there.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			d, raw, err := c.UndeleteDoc(cmd.Context(), id)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "undeleted %s: %s\n", cmp.Or(cli.DocRef(d), d.Slug), d.Title)
			return nil
		},
	}
	return cmd
}

// newDocReviseCmd is one command over the four candidate-revision verbs
// (WL-REQ-170): bare opens a candidate, --file updates its body, --accept lands
// it as the document's next version, --discard withdraws it without landing.
// The three flags are mutually exclusive — landing a body written in the same
// breath would skip the read a candidate revision exists for, and discarding
// one in the same breath as editing or landing it is incoherent.
func newDocReviseCmd() *cobra.Command {
	var file string
	var accept, discard bool
	cmd := &cobra.Command{
		Use:               "revise <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "Open, update, land, or discard a document's candidate revision",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}

			var raw []byte
			var msg string
			switch {
			case accept:
				d, r, err := c.AcceptDocRevision(cmd.Context(), id)
				if err != nil {
					return err
				}
				raw, msg = r, fmt.Sprintf("accepted revision on doc %d: now version %d", d.ID, d.Version)
			case discard:
				d, r, err := c.DiscardDocRevision(cmd.Context(), id)
				if err != nil {
					return err
				}
				raw, msg = r, fmt.Sprintf("discarded the candidate revision on doc %d", d.ID)
			case cmd.Flags().Changed("file"):
				body, err := readBodyFile(cmd, file)
				if err != nil {
					return err
				}
				rev, r, err := c.UpdateDocRevision(cmd.Context(), id, body)
				if err != nil {
					return err
				}
				raw, msg = r, fmt.Sprintf("updated candidate revision on doc %d", rev.Doc)
			default:
				rev, r, err := c.ReviseDoc(cmd.Context(), id)
				if err != nil {
					return err
				}
				raw, msg = r, fmt.Sprintf("opened a candidate revision on doc %d", rev.Doc)
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", `replace the open candidate's body with this file ("-" for stdin)`)
	pathFlag(cmd, "file", true)
	cmd.Flags().BoolVar(&accept, "accept", false, "land the open candidate as the document's next version")
	cmd.Flags().BoolVar(&discard, "discard", false, "withdraw the open candidate without landing it")
	cmd.MarkFlagsMutuallyExclusive("file", "accept", "discard")
	return cmd
}
