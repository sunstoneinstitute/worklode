package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/run"
)

// What one bundle may hold. An agent that makes more has lost its way, and
// its bundle is kept as a file for a person.
const (
	maxRefs    = 300
	maxCommits = 5000
	maxHeader  = 1 << 20
	maxCommit  = 1 << 20 // bytes of one commit's own text
	// maxFiles is how many files one commit may have beyond those of the
	// default branch, and how many all of them may change together. A bundle of
	// a kilobyte can name a billion, by putting the same folder everywhere.
	maxFiles = 200_000
	maxNames = 64 << 20 // bytes of their names
	// All the changed files together may have this many times MaxFile, so that
	// somebody can still read the change.
	maxFilesFull = 4
)

// bundleHead is what a git bundle says before its pack.
type bundleHead struct {
	needs []string          // commits the reader must have
	refs  map[string]string // ref: commit
	size  int64             // bytes before the pack
}

var isSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func readBundleHead(f io.Reader) (bundleHead, error) {
	h := bundleHead{refs: map[string]string{}}
	in := bufio.NewReader(io.LimitReader(f, maxHeader))
	for first := true; ; first = false {
		l, err := in.ReadString('\n')
		if err != nil {
			return h, errors.New("it is no git bundle, or its header is cut off or too long")
		}
		h.size += int64(len(l))
		l = strings.TrimSuffix(l, "\n")
		switch {
		case first:
			if l != "# v2 git bundle" && l != "# v3 git bundle" {
				return h, errors.New("it is no git bundle")
			}
		case l == "":
			return h, nil
		case strings.HasPrefix(l, "@"):
			if l != "@object-format=sha1" && l != "@object-format=sha256" {
				return h, fmt.Errorf("it needs %q, which is not expected", l)
			}
		case strings.HasPrefix(l, "-"):
			sha, _, _ := strings.Cut(l[1:], " ")
			if !isSHA.MatchString(sha) {
				return h, errors.New("its header is broken")
			}
			h.needs = append(h.needs, sha)
		default:
			sha, ref, ok := strings.Cut(l, " ")
			if !ok || !isSHA.MatchString(sha) {
				return h, errors.New("its header is broken")
			}
			if h.refs[ref] = sha; len(h.refs) > maxRefs {
				return h, errors.New("it holds too many refs")
			}
		}
	}
}

// Save takes the work in a bundle over. See Repo.
//
// Nothing in the bundle is trusted. Its objects go into a repository of their
// own first, where git checks every one of them, and only the refs an export
// may write are looked at. What passes is copied, and then the refs change
// together.
func (g *GitRepo) Save(ctx context.Context, branch, bundle string) (Saved, error) {
	main, err := g.main(ctx, anyAge)
	if err != nil {
		return Saved{}, err
	}
	if err := g.check(ctx, branch); err != nil {
		return Saved{}, err
	}
	refuse := func(err error) (Saved, error) {
		if ctx.Err() != nil {
			return Saved{}, ctx.Err() // git was cut off, which says nothing about the work
		}
		return Saved{}, &RefusedError{What: "take the work of " + branch + " over", Err: err}
	}

	f, err := os.Open(bundle) //nolint:gosec // the runner's own file
	if err != nil {
		return Saved{}, fmt.Errorf("open the bundle: %w", err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return Saved{}, fmt.Errorf("open the bundle: %w", err)
	} else if info.Size() > g.cfg.MaxBundle {
		return refuse(fmt.Errorf("the bundle is %d MiB, and %d are allowed", info.Size()>>20, g.cfg.MaxBundle>>20))
	}
	head, err := readBundleHead(f)
	if err != nil {
		return refuse(fmt.Errorf("the bundle cannot be read: %w", err))
	}
	tip, snapshot := head.refs["refs/heads/"+branch], head.refs[SnapshotRef]
	if tip == "" {
		return refuse(errors.New("the bundle does not hold the branch"))
	}
	tips := []string{tip}
	if snapshot != "" {
		tips = append(tips, snapshot)
	}
	var others []string
	for ref, sha := range head.refs {
		if strings.HasPrefix(ref, OtherRefs) && !slices.Contains(tips, sha) {
			others = append(others, sha)
		}
	}
	slices.Sort(others)
	others = slices.Compact(others)
	tips = append(tips, others...)

	q, remove, err := g.quarantine(ctx)
	if err != nil {
		return Saved{}, err
	}
	defer remove()
	for _, sha := range head.needs {
		if _, err := g.git(ctx, q, "cat-file", "-e", sha+"^{commit}"); err != nil {
			return refuse(fmt.Errorf("the bundle builds on %s, which is not here", short(sha)))
		}
	}
	if _, err := f.Seek(head.size, io.SeekStart); err != nil {
		return Saved{}, fmt.Errorf("read the bundle: %w", err)
	}
	pack := q
	pack.input = f
	if _, err := g.git(ctx, pack, "index-pack", "--stdin", "--fix-thin", "--strict", fmt.Sprintf("--max-input-size=%d", g.cfg.MaxBundle)); err != nil {
		return refuse(fmt.Errorf("git refuses what the bundle holds: %w", err))
	}
	for _, sha := range tips {
		if _, err := g.git(ctx, q, "cat-file", "-e", sha+"^{commit}"); err != nil {
			return refuse(fmt.Errorf("the bundle names %s and does not hold that commit", short(sha)))
		}
	}

	old, err := g.resolve(ctx, workRef(branch))
	if err != nil {
		return Saved{}, err
	}
	have := []string{main}
	if old != "" {
		have = append(have, old)
	}
	tips, left, err := g.sift(ctx, q, tips, snapshot, have, main)
	if refused(err) {
		return refuse(errors.Unwrap(err))
	}
	if err != nil {
		return Saved{}, err
	}
	if snapshot != "" && !slices.Contains(tips, snapshot) {
		snapshot = ""
	}
	others = slices.DeleteFunc(others, func(sha string) bool { return !slices.Contains(tips, sha) })
	became, err := g.normalize(ctx, q, branch, tips, have)
	if err != nil {
		return Saved{}, err
	}

	// A snapshot belongs on top of the branch only when it was made there.
	// Otherwise the agent was in the middle of moving the branch.
	if snapshot != "" {
		// One without a parent was not made by an export, and is kept as well.
		if parent, err := g.line(ctx, q, "rev-parse", snapshot+"^"); err != nil || parent != tip {
			others, snapshot = append(others, snapshot), ""
		}
	}
	now := func(sha string) string { return orElse(became[sha], sha) }
	for i := range others {
		others[i] = now(others[i])
	}
	s, err := g.take(ctx, q, branch, now(tip), now(snapshot), others, main)
	if err != nil {
		return Saved{}, err
	}
	begun, err := g.resolve(ctx, begunRef(branch))
	if err != nil {
		return Saved{}, err
	}
	s.Left, s.Added = left, s.Changed
	if begun != "" {
		s.Added = s.SHA != begun
	}
	return s, nil
}

// sift returns the commits of tips that may be taken over, and says what stays
// behind. The first of them is the branch: a RefusedError is about that one.
// What the agent committed was meant to be published. Anything else is often
// what its tools left behind, and must not cost the change.
func (g *GitRepo) sift(ctx context.Context, q opt, tips []string, snapshot string, have []string, main string) (good []string, left string, err error) {
	if err := g.inspect(ctx, q, tips, have, main); !refused(err) || len(tips) == 1 {
		return tips, "", err
	}
	good = tips[:1:1]
	if err := g.inspect(ctx, q, good, have, main); err != nil {
		return nil, "", err
	}
	var parts []string
	var side error // why the first commit beside the branch was refused
	count := 0
	for _, sha := range tips[1:] {
		// All of it together must still pass, so each one is added to the rest.
		err := g.inspect(ctx, q, append(slices.Clone(good), sha), have, main)
		switch {
		case err == nil:
			good = append(good, sha)
		case !refused(err):
			return nil, "", err
		case sha == snapshot:
			parts = append(parts, fmt.Sprintf("its uncommitted files (%v)", errors.Unwrap(err)))
		default:
			if count++; side == nil {
				side = errors.Unwrap(err)
			}
		}
	}
	if count > 0 {
		parts = append(parts, fmt.Sprintf("%d commits beside its branch (%v)", count, side))
	}
	return good, strings.Join(parts, " and "), nil
}

// quarantine makes a repository that can read the bare copy's objects and
// writes only its own.
func (g *GitRepo) quarantine(ctx context.Context) (opt, func(), error) {
	dir, remove, err := g.temp("bundle")
	if err != nil {
		return opt{}, nil, err
	}
	q := opt{dir: dir}
	objects, err := filepath.Abs(filepath.Join(g.cfg.Dir, "objects"))
	if err == nil {
		_, err = g.git(ctx, q, "init", "--quiet", "--bare", "--template=")
	}
	if err == nil {
		err = os.MkdirAll(filepath.Join(dir, "objects", "info"), 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "objects", "info", "alternates"), []byte(objects+"\n"), 0o600)
	}
	if err != nil {
		remove()
		return opt{}, nil, fmt.Errorf("make a place for the bundle: %w", err)
	}
	return q, remove, nil
}

// parts splits what git writes at its zero bytes, and stops git when there are
// too many or they are too long.
type parts struct {
	each  func(string)
	count int // how many more there may be
	bytes int // how many more bytes
	rest  []byte
	over  bool
}

func (p *parts) Write(b []byte) (int, error) {
	n := len(b)
	for {
		i := bytes.IndexByte(b, 0)
		if p.bytes -= len(b[:max(i, 0)]); i < 0 {
			p.bytes -= len(b)
		}
		if p.count <= 0 || p.bytes < 0 {
			p.over = true
			return 0, errors.New("it is too much")
		}
		if i < 0 {
			p.rest = append(p.rest, b...)
			return n, nil
		}
		if p.count--; p.each != nil {
			p.each(string(append(p.rest, b[:i]...)))
		}
		p.rest, b = p.rest[:0], b[i+1:]
	}
}

// parts runs git and hands each part of what it writes to each. It reports
// over when git wrote more parts than count, or more bytes than size.
func (g *GitRepo) parts(ctx context.Context, o opt, count, size int, each func(string), args ...string) (left int, over bool, err error) {
	p := &parts{each: each, count: count, bytes: size}
	err = g.stream(ctx, o, p, args...)
	if p.over && ctx.Err() == nil {
		return 0, true, nil
	}
	return p.count, false, err
}

// inspect looks at every file the new commits add or change, and refuses
// what must not get into a branch the runner pushes.
func (g *GitRepo) inspect(ctx context.Context, q opt, tips, have []string, main string) error {
	no := func(format string, args ...any) error {
		return &RefusedError{What: "inspect", Err: fmt.Errorf(format, args...)}
	}
	list := q
	list.stdin = strings.Join(tips, "\n") + "\n^" + strings.Join(have, "\n^") + "\n"
	out, err := g.git(ctx, list, "rev-list", "--stdin", "--no-commit-header", "--format=%H %T", fmt.Sprintf("--max-count=%d", maxCommits+1))
	if err != nil {
		return err
	}
	if strings.Count(out, "\n") > maxCommits {
		return no("it holds more than %d commits", maxCommits)
	}
	if out == "" {
		return nil
	}
	var commits strings.Builder
	var trees []string
	for l := range strings.Lines(out) {
		sha, tree, _ := strings.Cut(strings.TrimSpace(l), " ")
		commits.WriteString(sha + "\n")
		trees = append(trees, tree)
	}
	all := q
	all.stdin = commits.String()
	if out, err = g.git(ctx, all, "cat-file", "--batch-check=%(objectsize) %(objectname)"); err != nil {
		return err
	}
	for l := range strings.Lines(out) {
		size, sha, _ := strings.Cut(strings.TrimSpace(l), " ")
		if n, err := strconv.ParseInt(size, 10, 64); err != nil || n > maxCommit {
			return no("the commit %s has %s bytes of text, and %d are allowed", short(sha), size, maxCommit)
		}
	}
	// Git holds the difference of two commits in memory, so each is counted
	// before they are compared.
	left, over, err := g.parts(ctx, q, 1<<30, 1<<30, nil, "ls-tree", "-r", "-z", "--name-only", main)
	if err != nil || over {
		return errors.Join(err, errors.New("the files of the default branch cannot be counted"))
	}
	allowed := 1<<30 - left + maxFiles
	slices.Sort(trees)
	for _, tree := range slices.Compact(trees) {
		if _, over, err := g.parts(ctx, q, allowed, allowed*400, nil, "ls-tree", "-r", "-z", "--name-only", tree); err != nil {
			return err
		} else if over {
			return no("a commit has more than %d files", allowed)
		}
	}

	seen := map[string]bool{}
	var blobs, targets []string
	links := map[string][]string{} // blob: where a link to its content stands
	var meta []string              // of the file whose name comes next
	var bad error
	file := func(part string) {
		if meta == nil {
			if m := strings.Fields(strings.TrimPrefix(part, ":")); len(m) == 5 && strings.HasPrefix(part, ":") {
				meta = m
			} // else it is a commit's name
			return
		}
		name, mode, blob := part, meta[1], meta[3]
		meta = nil
		if bad != nil || mode == "000000" || seen[mode+blob+name] {
			return
		}
		seen[mode+blob+name] = true
		if why := badPath(name); why != "" {
			bad = no("the file %q %s", name, why)
			return
		}
		switch mode {
		case "120000":
			if links[blob] == nil {
				targets = append(targets, blob)
			}
			links[blob] = append(links[blob], name)
		case "160000":
			if !g.onMain(ctx, q, main, name, blob) {
				bad = no("%q adds or moves a submodule", name)
			}
		default:
			blobs = append(blobs, blob+" "+name)
		}
	}
	_, over, err = g.parts(ctx, all, 3*maxFiles, maxNames, file,
		"diff-tree", "--stdin", "--root", "-r", "-m", "-z", "--raw", "--no-abbrev", "--no-renames", "--no-commit-id")
	switch {
	case bad != nil:
		return bad
	case err != nil:
		return err
	case over:
		return no("its commits change more than %d files", maxFiles)
	}
	if len(blobs) > 0 {
		sizes := q
		sizes.stdin = strings.Join(blobs, "\n") + "\n"
		out, err := g.git(ctx, sizes, "cat-file", "--buffer", "--batch-check=%(objectsize) %(rest)")
		if err != nil {
			return err
		}
		var sum int64
		for l := range strings.Lines(out) {
			size, name, _ := strings.Cut(strings.TrimSuffix(l, "\n"), " ")
			n, err := strconv.ParseInt(size, 10, 64)
			if err == nil && n > g.cfg.MaxFile {
				return no("the file %q has %d MiB, and %d are allowed", name, n>>20, g.cfg.MaxFile>>20)
			}
			if sum += n; sum > maxFilesFull*g.cfg.MaxFile {
				return no("the files its commits change have more than %d MiB together", maxFilesFull*g.cfg.MaxFile>>20)
			}
		}
	}
	for _, blob := range targets {
		target, err := g.git(ctx, q, "cat-file", "blob", blob)
		if err != nil {
			return err
		}
		for _, name := range links[blob] {
			if leaves(name, target) && !g.onMain(ctx, q, main, name, blob) {
				return no("the link %q leads out of the repository, to %q", name, target)
			}
		}
	}
	return nil
}

// onMain reports whether the default branch has the same thing in the same
// place, so that merging it into a task's branch is not refused.
func (g *GitRepo) onMain(ctx context.Context, q opt, main, name, sha string) bool {
	got, err := g.line(ctx, q, "rev-parse", "--verify", "--quiet", "--end-of-options", main+":"+name)
	return err == nil && got == sha
}

// badPath says what is wrong with a path. Git has refused most of this
// already; what a file system might take for .git is refused here for sure.
func badPath(p string) string {
	if strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\\\n\r") {
		return "has a name that is no plain path"
	}
	for part := range strings.SplitSeq(p, "/") {
		switch plain := strings.ToLower(strings.TrimRight(part, ". ")); {
		case plain == ".git", plain == "git~1", strings.HasPrefix(plain, ".git:"):
			return "would be part of git's own files"
		case part == "", part == ".", part == "..":
			return "leads out of the repository"
		}
	}
	return ""
}

// leaves reports whether a link at name with this target leads out of the
// tree it stands in.
func leaves(name, target string) bool {
	if path.IsAbs(target) || strings.Contains(target, "\\") {
		return true
	}
	at := path.Join(path.Dir(name), target)
	return at == ".." || strings.HasPrefix(at, "../") || badPath(at) != "" && at != "."
}

// normalize gives every new commit of a bundle the author and the message the
// repository uses for agents, and says what each became. The same commits
// always become the same commits, so saving twice changes nothing.
func (g *GitRepo) normalize(ctx context.Context, q opt, branch string, tips, have []string) (map[string]string, error) {
	g.mu.Lock()
	trailers := g.trailers[branch]
	g.mu.Unlock()
	list := q
	list.stdin = strings.Join(tips, "\n") + "\n^" + strings.Join(have, "\n^") + "\n"
	out, err := g.git(ctx, list, "rev-list", "--stdin", "--topo-order", "--reverse")
	if err != nil {
		return nil, err
	}
	became := map[string]string{}
	for _, sha := range strings.Fields(out) {
		raw, err := g.git(ctx, q, "cat-file", "commit", sha)
		if err != nil {
			return nil, err
		}
		next, err := g.rewrite(raw, became, trailers)
		if err != nil {
			return nil, err
		}
		if next == raw {
			continue
		}
		w := q
		w.stdin = next
		if became[sha], err = g.line(ctx, w, "hash-object", "-t", "commit", "-w", "--stdin"); err != nil {
			return nil, err
		}
	}
	return became, nil
}

// rewrite returns a commit object with the agents' author, its new parents,
// and a message that does nothing but end with the trailers. It keeps the
// dates and drops a signature, which would no longer hold.
func (g *GitRepo) rewrite(raw string, became map[string]string, trailers []string) (string, error) {
	head, msg, _ := strings.Cut(raw, "\n\n")
	who := g.cfg.AuthorName + " <" + g.cfg.AuthorEmail + ">"
	var lines []string
	skipping := false
	for l := range strings.SplitSeq(head, "\n") {
		if strings.HasPrefix(l, " ") {
			if !skipping {
				lines = append(lines, l)
			}
			continue
		}
		key, val, _ := strings.Cut(l, " ")
		skipping = key != "tree" && key != "parent" && key != "author" && key != "committer"
		switch key {
		case "tree":
		case "parent":
			if to := became[val]; to != "" {
				l = "parent " + to
			}
		case "author", "committer":
			i := strings.LastIndex(val, "> ")
			if i < 0 {
				return "", fmt.Errorf("a commit has the %s line %q", key, val)
			}
			l = key + " " + who + val[i+1:]
		default:
			continue // a signature, an encoding, or something an agent made up
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n") + "\n\n" + run.CommitText(msg, trailers), nil
}

// take copies the checked commits over and moves the task's refs to them.
func (g *GitRepo) take(ctx context.Context, q opt, branch, sha, snapshot string, others []string, main string) (Saved, error) {
	in := "refs/worklode/incoming/" + esc(branch) + "/"
	want := map[string]string{"head": sha}
	if snapshot != "" {
		want["snapshot"] = snapshot
	}
	for _, o := range others {
		want["other-"+o] = o
	}
	var mark, drop []string
	fetch := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", q.dir}
	for name, at := range want {
		mark = append(mark, "update "+in+name+" "+at)
		drop = append(drop, "delete "+in+name)
		fetch = append(fetch, "+"+in+name+":"+in+name)
	}
	w := q
	w.stdin = strings.Join(mark, "\n") + "\n"
	if _, err := g.git(ctx, w, "update-ref", "--stdin"); err != nil {
		return Saved{}, err
	}
	if _, err := g.git(ctx, opt{}, fetch...); err != nil {
		return Saved{}, err
	}

	oldHead, err := g.resolve(ctx, workRef(branch))
	if err != nil {
		return Saved{}, err
	}
	oldSnap, err := g.resolve(ctx, snapshotRef(branch))
	if err != nil {
		return Saved{}, err
	}
	tx := []string{"update " + workRef(branch) + " " + sha}
	if oldHead != "" && oldHead != sha {
		if on, err := g.isAncestor(ctx, oldHead, sha); err != nil {
			return Saved{}, err
		} else if !on {
			tx = append(tx, "update "+keptRefs(branch)+short(oldHead)+" "+oldHead)
		}
	}
	switch {
	case snapshot != "":
		tx = append(tx, "update "+snapshotRef(branch)+" "+snapshot)
	case oldSnap != "":
		// The files were committed since, or the agent threw them away.
		tx = append(tx, "update "+keptRefs(branch)+short(oldSnap)+" "+oldSnap, "delete "+snapshotRef(branch))
	}
	for _, o := range others {
		tx = append(tx, "update "+otherRefs(branch)+short(o)+" "+o)
	}
	if err := g.refs(ctx, append(tx, drop...)...); err != nil {
		return Saved{}, err
	}
	changed, err := g.changed(ctx, main, sha)
	if err != nil {
		return Saved{}, err
	}
	out, err := g.git(ctx, opt{}, "for-each-ref", "--format=%(objectname)", otherRefs(branch))
	if err != nil {
		return Saved{}, err
	}
	return Saved{SHA: sha, Snapshot: snapshot, Changed: changed, Other: len(strings.Fields(out))}, nil
}

// base is where the branch left the default branch.
func (g *GitRepo) base(ctx context.Context, main, sha string) (string, error) {
	base, err := g.line(ctx, opt{}, "merge-base", main, sha)
	if err != nil {
		return "", fmt.Errorf("find where %s left the default branch: %w", short(sha), err)
	}
	return base, nil
}

func (g *GitRepo) changed(ctx context.Context, main, sha string) (bool, error) {
	base, err := g.base(ctx, main, sha)
	if err != nil {
		return false, err
	}
	is, err := g.line(ctx, opt{}, "rev-parse", sha+"^{tree}")
	if err != nil {
		return false, err
	}
	was, err := g.line(ctx, opt{}, "rev-parse", base+"^{tree}")
	return is != was, err
}

// Diff returns the change branch makes. See Repo.
func (g *GitRepo) Diff(ctx context.Context, branch string) (run.Diff, error) {
	sha, main, err := g.changeOf(ctx, branch)
	if err != nil {
		return run.Diff{}, err
	}
	d, _, err := g.diffOf(ctx, main, sha)
	return d, err
}

// changeOf returns the newest commit of branch's work, and the default branch.
func (g *GitRepo) changeOf(ctx context.Context, branch string) (sha, main string, err error) {
	if main, err = g.main(ctx, anyAge); err != nil {
		return "", "", err
	}
	if sha, err = g.work(ctx, branch); err != nil {
		return "", "", err
	}
	if sha == "" {
		return "", "", &RefusedError{What: "read the change of " + branch, Err: errors.New("nothing was saved of it")}
	}
	return sha, main, nil
}

// diffOf returns what sha changes since it left main, with both sides of each
// file as git stores them.
func (g *GitRepo) diffOf(ctx context.Context, main, sha string) (d run.Diff, sides [][2]side, err error) {
	base, err := g.base(ctx, main, sha)
	if err != nil {
		return d, nil, err
	}
	how := []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--find-renames", "--diff-algorithm=histogram"}
	raw, err := g.git(ctx, opt{}, append(how, "--raw", "--no-abbrev", "-z", base, sha)...)
	if err != nil {
		return d, nil, err
	}
	patch, err := g.git(ctx, opt{}, append(how, "--unified=0", base, sha)...)
	if err != nil {
		return d, nil, err
	}
	if d, sides, err = parseDiff(raw, patch); err != nil {
		return d, nil, err
	}
	return d, sides, g.readWhole(ctx, d.Files, sides)
}

const (
	maxText  = 4 << 20  // of one side of a file, for the rules to read it whole
	maxTexts = 64 << 20 // of one change
)

// side is a changed file before or after the change, as git stores it.
type side struct{ mode, blob string }

// readWhole fills in the text of each file before and after the change. It
// reads git's objects, so no attribute or filter has a say in it. A file with a
// side that is no text, or too long, gets neither.
func (g *GitRepo) readWhole(ctx context.Context, files []run.DiffFile, sides [][2]side) error {
	const none = "000000"
	var ask strings.Builder
	for _, two := range sides {
		for _, s := range two {
			if s.mode == "100644" || s.mode == "100755" {
				ask.WriteString(s.blob + "\n")
			}
		}
	}
	if ask.Len() == 0 {
		return nil
	}
	out, err := g.git(ctx, opt{stdin: ask.String()}, "cat-file", "--buffer", "--batch-check=%(objectname) %(objectsize)")
	if err != nil {
		return err
	}
	size := map[string]int{}
	for l := range strings.Lines(out) {
		blob, n, _ := strings.Cut(strings.TrimSpace(l), " ")
		if size[blob], err = strconv.Atoi(n); err != nil {
			return fmt.Errorf("git cannot read %s", short(blob))
		}
	}

	// What does not fit is left out here, before anything is read.
	text, left := map[string]string{}, maxTexts
	fits := make([]bool, len(files))
	for i, two := range sides {
		var more []string
		sum := 0
		fits[i] = true
		for _, s := range two {
			n, known := size[s.blob]
			switch _, have := text[s.blob]; {
			case s.mode == none:
			case !known, n > maxText:
				fits[i] = false
			case !have && !slices.Contains(more, s.blob):
				more, sum = append(more, s.blob), sum+n
			}
		}
		if fits[i] = fits[i] && sum <= left; !fits[i] {
			continue
		}
		left -= sum
		for _, blob := range more {
			text[blob] = ""
		}
	}
	if text, err = g.blobs(ctx, slices.Collect(maps.Keys(text))); err != nil {
		return err
	}
	isText := func(s side) bool {
		return s.mode == none || (utf8.ValidString(text[s.blob]) && !strings.Contains(text[s.blob], "\x00"))
	}
	for i, two := range sides {
		if !fits[i] || !isText(two[0]) || !isText(two[1]) {
			continue
		}
		files[i].Whole = true
		if two[0].mode != none {
			files[i].Old = text[two[0].blob]
		}
		if two[1].mode != none {
			files[i].New = text[two[1].blob]
		}
	}
	return nil
}

// blobs reads files from git's objects, by the names they have there.
func (g *GitRepo) blobs(ctx context.Context, names []string) (map[string]string, error) {
	text := make(map[string]string, len(names))
	if len(names) == 0 {
		return text, nil
	}
	out, err := g.git(ctx, opt{stdin: strings.Join(names, "\n") + "\n"}, "cat-file", "--buffer", "--batch=%(objectname) %(objectsize)")
	if err != nil {
		return nil, err
	}
	for out != "" {
		head, rest, _ := strings.Cut(out, "\n")
		blob, n, _ := strings.Cut(head, " ")
		at, err := strconv.Atoi(n)
		if err != nil || at < 0 || at >= len(rest) {
			return nil, fmt.Errorf("git cannot read %s", short(blob))
		}
		text[blob], out = rest[:at], rest[at+1:]
	}
	return text, nil
}

// parseDiff joins the two forms git writes the same diff in: one names the
// files without quoting, the other holds the lines.
func parseDiff(raw, patch string) (d run.Diff, sides [][2]side, err error) {
	bad := func(what string) (run.Diff, [][2]side, error) { return run.Diff{}, nil, errors.New(what) }
	fields := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
	var each []int // how many patches each file has
	for i := 0; i < len(fields) && fields[i] != ""; {
		meta := strings.Fields(fields[i])
		if len(meta) != 5 || i+1 >= len(fields) {
			return bad("git wrote a diff nobody here can read")
		}
		two := [2]side{{strings.TrimPrefix(meta[0], ":"), meta[2]}, {meta[1], meta[3]}}
		f := run.DiffFile{Status: meta[4][:1], Path: fields[i+1]}
		if was, is := two[0].mode, two[1].mode; is != was && is != "100644" && is != "000000" {
			f.Mode = is
		}
		n := 1
		i += 2
		switch f.Status {
		case "R", "C":
			if i >= len(fields) {
				return bad("git wrote a diff nobody here can read")
			}
			f.OldPath, f.Path = f.Path, fields[i]
			i++
			if f.Status == "C" {
				f.Status, f.OldPath, two[0].mode = "A", "", "000000"
			}
		case "T":
			f.Status, n = "M", 2 // taken away as one kind of file, added as another
		}
		d.Files, sides = append(d.Files, f), append(sides, two)
		each = append(each, n)
	}
	file, left, inHunk := -1, 0, false
	for l := range bytes.Lines([]byte(patch)) {
		text := strings.TrimSuffix(string(l), "\n")
		switch {
		case strings.HasPrefix(text, "diff --git "):
			if left--; left <= 0 {
				if file++; file >= len(d.Files) {
					return bad("git wrote a diff nobody here can read")
				}
				left = each[file]
			}
			inHunk = false
		case strings.HasPrefix(text, "@@ "):
			inHunk = true
		case !inHunk && file >= 0 && strings.HasPrefix(text, "Binary files "):
			d.Files[file].Binary = true
		case !inHunk || file < 0:
		case strings.HasPrefix(text, "+"):
			d.Files[file].Added = append(d.Files[file].Added, text[1:])
		case strings.HasPrefix(text, "-"):
			d.Files[file].Removed = append(d.Files[file].Removed, text[1:])
		}
	}
	if file != len(d.Files)-1 {
		return bad("git wrote two diffs that do not fit each other")
	}
	return d, sides, nil
}
