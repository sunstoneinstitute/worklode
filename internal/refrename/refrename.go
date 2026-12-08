// Package refrename rewrites citations of renamed refs outside the backbone
// (WL-REQ-1948): tracked files in a checkout, the titles and bodies of open
// pull requests, and commit messages on a branch. The backbone's own text is
// the server's business (WL-REQ-1947); this package runs on the caller's
// machine with the caller's git and gh credentials. Every rewrite goes
// through inlineref.Rename, so a citation means the same thing here as on
// the server.
package refrename

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/inlineref"
)

// maxFileSize bounds the files RewriteFiles reads: a tracked file larger
// than this is a data file, not prose that cites a ref.
const maxFileSize = 4 << 20

// RewriteFiles rewrites the citations of renames in every file git tracks
// under the checkout dir and leaves the changes uncommitted. A binary file
// (one holding a NUL byte) or one over maxFileSize is skipped. dryRun
// reports without writing.
func RewriteFiles(dir string, renames inlineref.Renames, dryRun bool) ([]cli.FileRewrite, error) {
	top, err := gitexec.Text(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("find the checkout to rewrite: %w", err)
	}
	out, err := gitexec.Bytes(top, "ls-files", "-z")
	if err != nil {
		return nil, err
	}
	var res []cli.FileRewrite
	for _, rel := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		if rel == "" {
			continue
		}
		path := filepath.Join(top, rel)
		fi, err := os.Lstat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxFileSize {
			continue // deleted in the worktree, a symlink, or too big
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return res, err
		}
		if bytes.IndexByte(data, 0) >= 0 {
			continue
		}
		text, n := inlineref.Rename(string(data), renames, nil)
		if n == 0 {
			continue
		}
		res = append(res, cli.FileRewrite{Path: rel, Citations: n})
		if !dryRun {
			if err := os.WriteFile(path, []byte(text), fi.Mode().Perm()); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

// Runner runs gh with args and returns its stdout; tests replace it.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

// GH runs the gh CLI with the caller's own credentials.
func GH(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

type pull struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}

// RewriteOpenPRs rewrites the citations of renames in the title and body of
// every open pull request in repos ("owner/name"). Merged and closed pull
// requests are left as they are (WL-REQ-1948). A pull request gh refuses to
// edit is reported with its error and the rest carry on.
func RewriteOpenPRs(ctx context.Context, gh Runner, repos []string, renames inlineref.Renames, dryRun bool) ([]cli.PRRewrite, error) {
	var res []cli.PRRewrite
	for _, repo := range repos {
		for page := 1; ; page++ {
			out, err := gh(ctx, "api", "-X", "GET",
				fmt.Sprintf("repos/%s/pulls?state=open&per_page=100&page=%d", repo, page))
			if err != nil {
				return res, err
			}
			var pulls []pull
			if err := json.Unmarshal(out, &pulls); err != nil {
				return res, fmt.Errorf("read open pull requests of %s: %w", repo, err)
			}
			for _, p := range pulls {
				title, nt := inlineref.Rename(p.Title, renames, nil)
				body, nb := inlineref.Rename(p.Body, renames, nil)
				if nt+nb == 0 {
					continue
				}
				r := cli.PRRewrite{Repo: repo, Number: p.Number, Citations: nt + nb}
				if !dryRun {
					if _, err := gh(ctx, "api", "-X", "PATCH", fmt.Sprintf("repos/%s/pulls/%d", repo, p.Number),
						"-f", "title="+title, "-f", "body="+body); err != nil {
						r.Error = err.Error()
					}
				}
				res = append(res, r)
			}
			if len(pulls) < 100 {
				break
			}
		}
	}
	return res, nil
}

// ErrDirty refuses a history rewrite over uncommitted work.
var ErrDirty = errors.New("the working tree has uncommitted changes; commit or stash them first")

// RewriteBranch rewrites the message of every commit on branch that cites a
// renamed ref, in the checkout dir, and force-pushes the result to remote
// with a lease on the head it read (WL-REQ-1948). The local branch must
// match remote's first, so the rewrite is of what everyone else has. Commits
// before the first one rewritten keep their SHAs; every later one gets a new
// SHA. A refused push leaves the rewritten branch local and is reported, not
// returned as an error.
func RewriteBranch(ctx context.Context, dir, remote, branch string, renames inlineref.Renames, dryRun bool) (cli.BranchRewrite, error) {
	res := cli.BranchRewrite{Branch: branch}
	if st, err := gitexec.Text(dir, "status", "--porcelain"); err != nil {
		return res, err
	} else if st != "" {
		return res, ErrDirty
	}
	if _, err := gitexec.Text(dir, "fetch", remote, branch); err != nil {
		return res, fmt.Errorf("fetch %s %s: %w", remote, branch, err)
	}
	local, err := gitexec.Text(dir, "rev-parse", "refs/heads/"+branch)
	if err != nil {
		return res, fmt.Errorf("no local branch %s: %w", branch, err)
	}
	upstream, err := gitexec.Text(dir, "rev-parse", "refs/remotes/"+remote+"/"+branch)
	if err != nil {
		return res, err
	}
	if local != upstream {
		return res, fmt.Errorf("local %s is at %.12s but %s/%s is at %.12s; bring it level first", branch, local, remote, branch, upstream)
	}
	res.OldHead = local
	first, count, err := firstCiting(dir, branch, renames)
	if err != nil || count == 0 {
		return res, err
	}
	res.Commits = count
	if dryRun {
		return res, nil
	}
	args := []string{"fast-export", "--no-data", "--signed-tags=strip", "--reference-excluded-parents"}
	if parent, ok := gitexec.Line(dir, "rev-parse", "--verify", "--quiet", first+"^"); ok {
		args = append(args, "^"+parent)
	}
	args = append(args, "refs/heads/"+branch)
	stream, err := gitexec.Bytes(dir, args...)
	if err != nil {
		return res, err
	}
	rewritten, err := rewriteStream(stream, renames)
	if err != nil {
		return res, err
	}
	imp := gitexec.CmdContext(ctx, dir, "fast-import", "--force", "--quiet")
	imp.Stdin = bytes.NewReader(rewritten)
	if out, err := imp.CombinedOutput(); err != nil {
		return res, fmt.Errorf("git fast-import: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if res.NewHead, err = gitexec.Text(dir, "rev-parse", "refs/heads/"+branch); err != nil {
		return res, err
	}
	if head, _ := gitexec.Line(dir, "symbolic-ref", "--quiet", "HEAD"); head == "refs/heads/"+branch {
		// Only messages changed, so the tree is the same: point the index
		// at the new head without touching the working tree.
		if _, err := gitexec.Text(dir, "reset", "--soft", res.NewHead); err != nil {
			return res, err
		}
	}
	if _, err := gitexec.Text(dir, "push", "--force-with-lease=refs/heads/"+branch+":"+res.OldHead,
		remote, "refs/heads/"+branch+":refs/heads/"+branch); err != nil {
		res.PushError = err.Error()
		return res, nil
	}
	res.Pushed = true
	return res, nil
}

// firstCiting finds the oldest commit on branch whose message cites a
// renamed ref, and how many do.
func firstCiting(dir, branch string, renames inlineref.Renames) (string, int, error) {
	out, err := gitexec.Bytes(dir, "log", "--format=%H%x00%B%x00", "refs/heads/"+branch)
	if err != nil {
		return "", 0, err
	}
	parts := strings.Split(string(out), "\x00")
	first, count := "", 0
	for i := 0; i+1 < len(parts); i += 2 {
		sha := strings.TrimSpace(parts[i])
		if _, n := inlineref.Rename(parts[i+1], renames, nil); n > 0 {
			first = sha // log is newest first, so the last hit is the oldest
			count++
		}
	}
	return first, count, nil
}

// rewriteStream rewrites the commit and tag messages in a fast-export
// stream. With --no-data every data block is a message.
func rewriteStream(stream []byte, renames inlineref.Renames) ([]byte, error) {
	in := bufio.NewReader(bytes.NewReader(stream))
	var out bytes.Buffer
	for {
		line, err := in.ReadString('\n')
		if line != "" {
			if n, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "data "); ok && !strings.HasPrefix(n, "<<") {
				size, perr := strconv.Atoi(n)
				if perr != nil {
					return nil, fmt.Errorf("fast-export stream: bad data line %q", line)
				}
				msg := make([]byte, size)
				if _, err := io.ReadFull(in, msg); err != nil {
					return nil, fmt.Errorf("fast-export stream: %w", err)
				}
				text, _ := inlineref.Rename(string(msg), renames, nil)
				fmt.Fprintf(&out, "data %d\n%s", len(text), text)
				continue
			}
			out.WriteString(line)
		}
		if err == io.EOF {
			return out.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
	}
}
