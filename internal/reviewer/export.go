package reviewer

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/review"
)

// Load builds the Change between the merge base of base and head, and head,
// from the repository at repo, exporting head's files into dir.
func Load(ctx context.Context, repo, base, head, dir string) (Change, error) {
	mergeBase, err := gitexec.Text(repo, "merge-base", base, head)
	if err != nil {
		return Change{}, err
	}
	diff, err := gitexec.Bytes(repo, "-c", "core.quotePath=false", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "-M", "-U8", mergeBase, head)
	if err != nil {
		return Change{}, err
	}
	// Every commit's message: the reasons a reviewer needs are often in an
	// earlier one.
	msg, err := gitexec.Text(repo, "log", "--reverse", "--format=%B", mergeBase+".."+head)
	if err != nil {
		return Change{}, err
	}
	title, body, _ := strings.Cut(msg, "\n")
	if err := export(ctx, repo, head, dir); err != nil {
		return Change{}, err
	}
	c := Change{Title: title, Body: strings.TrimSpace(body), Tree: dir}
	c.Diff, c.Unread = reviewable(string(diff))
	return c, nil
}

// export writes the files of commit head into dir, without git history. A
// symlink that leaves dir is dropped, since the agent would read through it.
func export(ctx context.Context, repo, head, dir string) error {
	cmd := gitexec.CmdContext(ctx, repo, "archive", "--format=tar", head)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("export %s: %w", head, err)
	}
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("export %s: %w", head, err)
	}
	werr := untar(out, dir)
	if werr != nil {
		_, _ = io.Copy(io.Discard, out)
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("export %s: %w: %s", head, err, tail(errOut.String()))
	}
	if werr != nil {
		return fmt.Errorf("export %s: %w", head, werr)
	}
	return nil
}

// untar writes regular files and links that stay inside dir.
func untar(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(r)
	var links []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return dropEscapes(root, links)
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if !filepath.IsLocal(name) {
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o755); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
				return err
			}
			if err := root.Symlink(h.Linkname, name); err != nil {
				return err
			}
			links = append(links, name)
		case tar.TypeReg:
			if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
				return err
			}
			f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		}
	}
}

// dropEscapes removes the links that lead out of root, or nowhere. It follows
// each one, because a link through another link can leave while its own text
// looks harmless; os.Root refuses to.
func dropEscapes(root *os.Root, links []string) error {
	for _, l := range links {
		if _, err := root.Stat(l); err == nil {
			continue
		}
		if err := root.Remove(l); err != nil {
			return err
		}
	}
	return nil
}

// reviewable drops the files of a unified diff that no one wrote by hand
// (lockfiles, generated output, vendored code, snapshots), leaving their
// headers, so the agent still sees that they changed. claimed are the ones
// that count as generated only by a line the change adds: an author could hide
// code from the reviewer that way.
func reviewable(diff string) (out string, claimed []string) {
	hunks := review.SplitDiff(diff)
	var b strings.Builder
	for _, sec := range fileDiffs(diff) {
		_, p := diffNames(sec)
		if ok, rule := review.Mechanical(p, hunks[p]); ok && written[rule] {
			head, _, _ := strings.Cut(sec, "\n@@")
			fmt.Fprintf(&b, "%s\n[%s file, hunks left out]\n", strings.TrimRight(head, "\n"), rule)
			if _, before := review.Mechanical(p, withoutAdded(hunks[p])); !written[before] {
				claimed = append(claimed, p)
			}
			continue
		}
		b.WriteString(sec)
	}
	return b.String(), claimed
}

// withoutAdded are hunks with the lines the change adds taken out.
func withoutAdded(hunks []string) []string {
	out := make([]string, len(hunks))
	for i, h := range hunks {
		for l := range strings.Lines(h) {
			if !strings.HasPrefix(l, "+") {
				out[i] += l
			}
		}
	}
	return out
}

// written are the rules of review.Mechanical that mean a tool wrote the file.
var written = map[string]bool{"lockfile": true, "generated": true, "vendored": true, "snapshot": true}

// fileDiffs splits a unified diff into one section per file.
func fileDiffs(diff string) []string {
	var out []string
	for i, sec := range strings.SplitAfter("\n"+diff, "\ndiff --git ") {
		if i > 0 {
			out = append(out, "diff --git "+strings.TrimSuffix(sec, "diff --git "))
		}
	}
	return out
}

// diffNames are the paths a file's diff section has before and after the
// change. A new or deleted file has the same one twice.
func diffNames(sec string) (old, name string) {
	head, _, _ := strings.Cut(sec, "\n@@")
	for _, l := range strings.Split(head, "\n") {
		for prefix, to := range map[string]*string{"--- a/": &old, "rename from ": &old, "+++ b/": &name, "rename to ": &name} {
			if p, ok := strings.CutPrefix(l, prefix); ok {
				*to = p
			}
		}
	}
	if old == "" && name == "" {
		// A binary file, an empty one or a mode change names it in the first line only.
		first, _, _ := strings.Cut(head, "\n")
		if i := strings.LastIndex(first, " b/"); i >= 0 {
			name = first[i+len(" b/"):]
		}
	}
	return cmp.Or(old, name), cmp.Or(name, old)
}
