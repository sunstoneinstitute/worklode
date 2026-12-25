package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/inlineref"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/refrename"
)

// renameOutput is `lode <kind> rename --json`'s contract: the server's
// report and what the client rewrote outside the backbone (WL-REQ-1948). It
// crosses no HTTP boundary, so it is declared here (WL-RULE-1349's modeNamed
// carve-out). A step that did not run is absent.
type renameOutput struct {
	Result model.RefRenameResult `json:"result"`
	Files  []renameFileJSON      `json:"files,omitempty"`
	PRs    []renamePRJSON        `json:"pull_requests,omitempty"`
	Branch *renameBranchJSON     `json:"branch,omitempty"`
}

type renameFileJSON struct {
	Path      string `json:"path"`
	Citations int    `json:"citations"`
}

type renamePRJSON struct {
	Repo      string `json:"repo"`
	Number    int    `json:"number"`
	Citations int    `json:"citations"`
	Error     string `json:"error,omitempty"`
}

type renameBranchJSON struct {
	Branch    string `json:"branch"`
	Commits   int    `json:"commits"`
	OldHead   string `json:"old_head"`
	NewHead   string `json:"new_head,omitempty"`
	Pushed    bool   `json:"pushed"`
	PushError string `json:"push_error,omitempty"`
}

// newRenameCmd is `lode <kind> rename` (WL-REQ-1945): the server renames the
// node and rewrites the backbone; this then rewrites the current checkout's
// tracked files and, when asked, open pull requests and the default
// branch's commit messages (WL-REQ-1948).
func newRenameCmd(kind model.NodeKind) *cobra.Command {
	var project string
	var dryRun, noFiles, rewritePRs, rewriteMain, yes bool
	example := map[model.NodeKind]string{
		"doc": "WL-SPEC-9 WL-SPEC-12", "rule": "WL-REQ-15 WL-REQ-2000", "task": "WL-7 WL-912",
		"milestone": "WL-MILE-2 WL-MILE-5", "deliverable": "WL-DEL-3 WL-DEL-8",
	}[kind]
	cmd := &cobra.Command{
		Use:         fmt.Sprintf("rename <%s> [<new-ref>]", kind),
		Annotations: localUnless("--no-files, without --rewrite-main or --rewrite-prs"),
		Short:       fmt.Sprintf("Give a %s a new ref and rewrite every citation of the old one", kind),
		Long: fmt.Sprintf(`Give a %[1]s a new ref (WL-REQ-1945). Name the new ref, or pass --project
<KEY> to move the %[1]s to another project under its next number:

  lode %[1]s rename %[2]s
  lode %[1]s rename %[3]s --project DP

The server moves the %[1]s, reserves the old ref so it keeps resolving and is
never issued again (WL-RULE-1946), and rewrites every citation of it in the
backbone's current text (WL-REQ-1947). Moving a spec takes the rules it
arranges along.

Then, in the current checkout, every tracked file's citations are rewritten
and left uncommitted for review (--no-files skips this). Pull requests and
commit messages keep the old ref, which still resolves, unless asked:

  --rewrite-prs   edit the title and body of each open pull request in the
                  project's repos that cites the old ref, with your gh login
  --rewrite-main  rewrite the default branch's commit messages and
                  force-push it with a lease. Every later commit gets a new
                  SHA, so every clone and open branch must be rebased. Needs
                  --yes and a clean working tree.

--dry-run reports every step and writes nothing.`, kind, example, strings.Fields(example)[0]),
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			in := model.RefRenameInput{From: args[0], Project: project, Kind: kind, DryRun: dryRun}
			if len(args) == 2 {
				in.To = args[1]
			}
			if in.To == "" && in.Project == "" {
				return errors.New("name the new ref, or pass --project <KEY>")
			}
			if rewriteMain && !yes && !dryRun {
				return errors.New("--rewrite-main force-pushes rewritten history; pass --yes to confirm")
			}
			if rewriteMain && !dryRun {
				// Checked before anything moves, since the file rewrite
				// below dirties the tree.
				if st, err := gitexec.Text("", "status", "--porcelain"); err != nil {
					return fmt.Errorf("--rewrite-main needs a git checkout: %w", err)
				} else if st != "" {
					return refrename.ErrDirty
				}
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			res, _, err := c.RenameRef(ctx, in)
			if err != nil {
				return err
			}
			renames := inlineref.Renames{}
			for _, r := range res.Renames {
				renames[r.From] = r.To
			}
			out := renameOutput{Result: res}
			var files []cli.FileRewrite
			var prs []cli.PRRewrite
			var branch *cli.BranchRewrite
			var failed []string
			if rewriteMain {
				b, err := refrename.RewriteBranch(ctx, "", "origin", defaultBranch(), renames, dryRun)
				if err != nil {
					failed = append(failed, "default branch: "+err.Error())
				} else {
					branch = &b
					if b.PushError != "" {
						failed = append(failed, "push: "+b.PushError)
					}
				}
			}
			if !noFiles && gitexec.OK("", "rev-parse", "--is-inside-work-tree") {
				if files, err = refrename.RewriteFiles("", renames, dryRun); err != nil {
					failed = append(failed, "files: "+err.Error())
				}
				if files == nil {
					files = []cli.FileRewrite{}
				}
			}
			if rewritePRs {
				repos, err := renameRepos(cmd, c, res.Renames)
				if err == nil {
					prs, err = refrename.RewriteOpenPRs(ctx, refrename.GH, repos, renames, dryRun)
				}
				if err != nil {
					failed = append(failed, "pull requests: "+err.Error())
				}
				if prs == nil {
					prs = []cli.PRRewrite{}
				}
				for _, p := range prs {
					if p.Error != "" {
						failed = append(failed, fmt.Sprintf("%s#%d: %s", p.Repo, p.Number, p.Error))
					}
				}
			}
			if jsonOut(cmd) {
				out.Files, out.PRs, out.Branch = renameJSON(files, prs, branch)
				if err := printJSON(cmd, out); err != nil {
					return err
				}
			} else {
				cli.RefRenameRender(cmd.OutOrStdout(), res, files, prs, branch)
			}
			if len(failed) > 0 {
				return fmt.Errorf("the backbone was renamed, but: %s", strings.Join(failed, "; "))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "move to this project key, under its next number")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report every rewrite and write nothing")
	cmd.Flags().BoolVar(&noFiles, "no-files", false, "leave the current checkout's files alone")
	cmd.Flags().BoolVar(&rewritePRs, "rewrite-prs", false, "also rewrite the titles and bodies of open pull requests, with gh")
	cmd.Flags().BoolVar(&rewriteMain, "rewrite-main", false, "also rewrite the default branch's commit messages and force-push it")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm --rewrite-main")
	return cmd
}

// defaultBranch is origin's default branch, "main" when origin names none.
func defaultBranch() string {
	if ref, ok := gitexec.Line("", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); ok {
		if b, found := strings.CutPrefix(ref, "origin/"); found {
			return b
		}
	}
	return "main"
}

// renameRepos lists the repos of every project a rename touched.
func renameRepos(cmd *cobra.Command, c *cli.Client, renames []model.RefRename) ([]string, error) {
	keys := map[string]bool{}
	for _, r := range renames {
		for _, ref := range []string{r.From, r.To} {
			k, _, _ := strings.Cut(ref, "-")
			keys[k] = true
		}
	}
	list, _, err := c.ListProjects(cmd.Context())
	if err != nil {
		return nil, err
	}
	var repos []string
	for _, p := range list.Projects {
		if !keys[p.Key] {
			continue
		}
		for _, r := range p.Repos {
			if !slices.Contains(repos, r.Repo) {
				repos = append(repos, r.Repo)
			}
		}
	}
	return repos, nil
}

func renameJSON(files []cli.FileRewrite, prs []cli.PRRewrite, branch *cli.BranchRewrite) ([]renameFileJSON, []renamePRJSON, *renameBranchJSON) {
	var fs []renameFileJSON
	for _, f := range files {
		fs = append(fs, renameFileJSON(f))
	}
	var ps []renamePRJSON
	for _, p := range prs {
		ps = append(ps, renamePRJSON(p))
	}
	if branch == nil {
		return fs, ps, nil
	}
	b := renameBranchJSON(*branch)
	return fs, ps, &b
}
