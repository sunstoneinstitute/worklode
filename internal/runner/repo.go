package runner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// SavedPrefix starts the name of every branch that holds unfinished work on
// GitHub.
const SavedPrefix = "worklode/saved/"

// RepoConfig is what a GitRepo needs.
type RepoConfig struct {
	Dir string // where the bare copy lives; made when missing
	URL string // the repository on GitHub; a path in tests and simulations
	// Token is GitHub's, for an https URL; nil sends none. It reaches git in
	// its environment only: no config file, no URL, no argument and no clone
	// ever holds it.
	Token         Credential
	DefaultBranch string // asked from the remote when empty
	// AuthorName and AuthorEmail are who an agent's commits are by.
	AuthorName  string
	AuthorEmail string
	// MaxBundle and MaxFile limit what is taken out of a sandbox, in bytes.
	// They default to 512 MiB and to 50 MiB, half of what GitHub refuses.
	MaxBundle int64
	MaxFile   int64
	Secrets   *Secrets         // what must not be pushed; nil knows only the formats
	Now       func() time.Time // defaults to the real clock
}

// GitRepo is a Repo on a bare git repository of the runner's own.
//
// In it, for a task branch b (its slashes escaped):
//
//	refs/remotes/origin/<default>   the default branch, as last fetched
//	refs/worklode/work/b            the newest finished commit of the task
//	refs/worklode/snapshot/b        files that were not committed on top of it
//	refs/worklode/begun/b           where the last workspace began
//	refs/worklode/pushed/b          what the runner last pushed as b
//	refs/worklode/pushing/b         what it was about to push, across a kill
//	refs/worklode/other/b/<sha>     work the agent did beside its branch
//	refs/worklode/kept/b/<sha>      heads and snapshots that newer ones replaced
type GitRepo struct {
	cfg  RepoConfig
	hide redactor

	fetching sync.Mutex // held while the default branch is fetched
	mu       sync.Mutex // guards what follows
	ready    bool
	def      string
	fetched  time.Time
	trailers map[string][]string
	named    map[string]earlier // by branch
	// ran is called after every git command, for tests that stop the runner
	// there.
	ran func()
}

const (
	// fetchEvery is how old the default branch may be for a clone.
	fetchEvery = 30 * time.Second
	// anyAge takes the default branch as it is here, so that work can be saved
	// and compared while GitHub is away.
	anyAge = time.Duration(-1)
)

// NewRepo returns the repository in cfg.Dir. It makes the bare copy on first
// use, so a remote that is away does not stop the runner from starting.
func NewRepo(cfg RepoConfig) (*GitRepo, error) {
	if cfg.Dir == "" || cfg.URL == "" || cfg.AuthorName == "" || cfg.AuthorEmail == "" {
		return nil, errors.New("a repository needs a directory, a URL and an author")
	}
	if cfg.MaxBundle <= 0 {
		cfg.MaxBundle = 512 << 20
	}
	if cfg.MaxFile <= 0 {
		cfg.MaxFile = 50 << 20
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	g := &GitRepo{cfg: cfg, def: cfg.DefaultBranch, trailers: map[string][]string{}, named: map[string]earlier{}}
	if u, err := url.Parse(cfg.URL); err == nil && u.User != nil {
		return nil, errors.New("the repository's URL may not hold a credential")
	}
	if cfg.Token != nil && !strings.HasPrefix(cfg.URL, "https://") {
		return nil, errors.New("a token is only sent over https")
	}
	return g, nil
}

// remoteGit runs a git command that talks to GitHub, with the credential for
// it. Nothing else is given one.
func (g *GitRepo) remoteGit(ctx context.Context, args ...string) (string, error) {
	if g.cfg.Token == nil {
		return g.git(ctx, opt{}, args...)
	}
	token, err := g.cfg.Token(ctx)
	if err != nil {
		return "", errors.New("get the GitHub credential: " + g.hide.clean(err.Error()))
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	g.hide.add(token, basic)
	return g.git(ctx, opt{env: []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http." + g.cfg.URL + ".extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic " + basic,
	}}, args...)
}

func short(sha string) string { return sha[:min(len(sha), 10)] }

// SetTrailers sets the lines every commit saved for branch ends with.
func (g *GitRepo) SetTrailers(branch string, lines []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.trailers[branch] = slices.Clone(lines)
}

// esc makes a branch name one component of a ref, so that the branches a and
// a/b can both have one.
func esc(branch string) string {
	return strings.ReplaceAll(strings.ReplaceAll(branch, "%", "%25"), "/", "%2F")
}

func workRef(b string) string     { return "refs/worklode/work/" + esc(b) }
func snapshotRef(b string) string { return "refs/worklode/snapshot/" + esc(b) }
func pushedRef(b string) string   { return "refs/worklode/pushed/" + esc(b) }
func pushingRef(b string) string  { return "refs/worklode/pushing/" + esc(b) }
func begunRef(b string) string    { return "refs/worklode/begun/" + esc(b) }
func copiedRef(b string) string   { return "refs/worklode/copied/" + esc(b) }
func copyingRef(b string) string  { return "refs/worklode/copying/" + esc(b) }
func otherRefs(b string) string   { return "refs/worklode/other/" + esc(b) + "/" }
func keptRefs(b string) string    { return "refs/worklode/kept/" + esc(b) + "/" }

// rejectedRefs hold the copies on GitHub of work whose branch a person deleted.
func rejectedRefs(b string) string { return "refs/worklode/rejected/" + esc(b) + "/" }

// passedOn is the part of the runner's environment git may see. The rest may
// hold credentials, or change what git does.
var passedOn = []string{
	"PATH", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR", "GIT_SSL_CAINFO", "GIT_EXEC_PATH", "CURL_CA_BUNDLE",
	"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy", "ALL_PROXY", "all_proxy",
	"GIT_OPTIONAL_LOCKS", "GIT_TERMINAL_PROMPT",
}

// opt is what one git call needs beyond its arguments.
type opt struct {
	dir   string // defaults to the bare copy
	stdin string
	input io.Reader // instead of stdin, for what does not fit in memory
	env   []string
}

// git runs one command under settings of its own: no user or system config,
// no hooks, no credential helper, no programs a repository could name.
func (g *GitRepo) git(ctx context.Context, o opt, args ...string) (string, error) {
	var out bytes.Buffer
	err := g.stream(ctx, o, &out, args...)
	return out.String(), err
}

// stream is git for output that may not fit in memory. When out returns an
// error, git is stopped.
func (g *GitRepo) stream(ctx context.Context, o opt, out io.Writer, args ...string) error {
	dir := o.dir
	if dir == "" {
		dir = g.cfg.Dir
	}
	cmd := gitexec.CmdContext(ctx, dir, append([]string{
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.attributesFile=/dev/null",
		"-c", "core.excludesFile=/dev/null", "-c", "core.quotePath=false", "-c", "core.symlinks=true",
		"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "protocol.file.allow=always",
		// A file too large to be taken over is read piece by piece until then.
		"-c", fmt.Sprintf("core.bigFileThreshold=%d", g.cfg.MaxFile+1),
		"-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=60", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "commit.gpgSign=false", "-c", "submodule.recurse=false",
	}, args...)...)
	var env []string
	for _, kv := range cmd.Env {
		if name, _, _ := strings.Cut(kv, "="); slices.Contains(passedOn, name) {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env,
		"HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_ASKPASS=/bin/false", "GIT_EDITOR=/bin/false", "LC_ALL=C",
		"GIT_AUTHOR_NAME="+g.cfg.AuthorName, "GIT_AUTHOR_EMAIL="+g.cfg.AuthorEmail,
		"GIT_COMMITTER_NAME="+g.cfg.AuthorName, "GIT_COMMITTER_EMAIL="+g.cfg.AuthorEmail)
	cmd.Env = append(cmd.Env, o.env...)
	// Asked to stop, git removes its lock files; killed, it leaves them.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	if o.input != nil {
		cmd.Stdin = o.input
	} else if o.stdin != "" {
		cmd.Stdin = strings.NewReader(o.stdin)
	}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		msg := g.hide.clean(strings.TrimSpace(stderr.String()))
		if len(msg) > 2000 {
			msg = "... " + msg[len(msg)-2000:]
		}
		return &gitexec.Error{Args: args, Stderr: msg, Err: err}
	}
	if g.ran != nil {
		g.ran()
	}
	return nil
}

// line is git with the output's surrounding space removed.
func (g *GitRepo) line(ctx context.Context, o opt, args ...string) (string, error) {
	out, err := g.git(ctx, o, args...)
	return strings.TrimSpace(out), err
}

// resolve returns the commit a ref names, or nothing.
func (g *GitRepo) resolve(ctx context.Context, ref string) (string, error) {
	sha, err := g.line(ctx, opt{}, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if gitexec.ExitCode(err) == 1 {
		return "", nil
	}
	return sha, err
}

// open makes the bare copy when there is none, and clears up after a runner
// that was killed. The runner's lock says nobody else is in there.
func (g *GitRepo) open(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ready {
		return nil
	}
	if err := os.MkdirAll(g.cfg.Dir, 0o700); err != nil {
		return fmt.Errorf("make the repository: %w", err)
	}
	if err := filepath.WalkDir(g.cfg.Dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".lock") {
			return os.Remove(path)
		}
		return err
	}); err != nil {
		return fmt.Errorf("clear old locks: %w", err)
	}
	if err := os.RemoveAll(g.scratch()); err != nil {
		return fmt.Errorf("clear old work: %w", err)
	}
	if err := os.MkdirAll(g.scratch(), 0o700); err != nil {
		return fmt.Errorf("make room for work: %w", err)
	}
	if _, err := g.git(ctx, opt{}, "init", "--quiet", "--bare", "--template="); err != nil {
		return err
	}
	if _, err := g.git(ctx, opt{}, "worktree", "prune"); err != nil {
		return err
	}
	g.ready = true
	return nil
}

// scratch holds what a command needs for a moment: a quarantine, a worktree.
func (g *GitRepo) scratch() string { return filepath.Join(g.cfg.Dir, "worklode-tmp") }

func (g *GitRepo) temp(name string) (string, func(), error) {
	dir, err := os.MkdirTemp(g.scratch(), name)
	if err != nil {
		return "", nil, fmt.Errorf("make room for work: %w", err)
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// main returns the newest commit of the default branch, fetching it when what
// is here is older than maxAge. When the remote is away, an older commit will
// do for everything but a rebase, which asks for age 0.
func (g *GitRepo) main(ctx context.Context, maxAge time.Duration) (string, error) {
	if err := g.open(ctx); err != nil {
		return "", err
	}
	here, err := g.mainHere(ctx)
	if err != nil || (here != "" && maxAge == anyAge) {
		return here, err
	}
	g.fetching.Lock()
	defer g.fetching.Unlock()
	g.mu.Lock()
	at := g.fetched
	g.mu.Unlock()
	if here != "" && maxAge > 0 && !at.IsZero() && g.cfg.Now().Sub(at) < maxAge {
		return here, nil
	}
	if err := g.fetchMain(ctx); err != nil {
		if here != "" && maxAge != 0 {
			return here, nil
		}
		return "", fmt.Errorf("fetch the default branch: %w", err)
	}
	here, err = g.mainHere(ctx)
	if err == nil && here == "" {
		err = errors.New("the default branch has no commit")
	}
	return here, err
}

// mainHere returns the default branch as it was last fetched, or nothing.
func (g *GitRepo) mainHere(ctx context.Context) (string, error) {
	if g.mainName() == "" {
		head, err := g.line(ctx, opt{}, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
		if err != nil {
			if gitexec.ExitCode(err) == 1 {
				return "", nil
			}
			return "", err
		}
		g.mu.Lock()
		g.def = strings.TrimPrefix(head, "refs/remotes/origin/")
		g.mu.Unlock()
	}
	return g.resolve(ctx, g.mainRef())
}

func (g *GitRepo) mainName() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.def
}

func (g *GitRepo) mainRef() string { return "refs/remotes/origin/" + g.mainName() }

func (g *GitRepo) fetchMain(ctx context.Context) error {
	name := g.mainName()
	if name == "" {
		out, err := g.remoteGit(ctx, "ls-remote", "--symref", g.cfg.URL, "HEAD")
		if err != nil {
			return err
		}
		for l := range strings.Lines(out) {
			if ref, ok := strings.CutPrefix(l, "ref: refs/heads/"); ok {
				name, _, _ = strings.Cut(ref, "\t")
			}
		}
		if name == "" {
			return errors.New("the remote names no default branch")
		}
	}
	ref := "refs/remotes/origin/" + name
	if _, err := g.remoteGit(ctx, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", g.cfg.URL, "+refs/heads/"+name+":"+ref); err != nil {
		return err
	}
	if _, err := g.git(ctx, opt{}, "symbolic-ref", "refs/remotes/origin/HEAD", ref); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.def, g.fetched = name, g.cfg.Now()
	return nil
}

// check refuses a branch the runner must never write.
func (g *GitRepo) check(ctx context.Context, branch string) error {
	_, err := g.git(ctx, opt{}, "check-ref-format", "refs/heads/"+branch)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || strings.HasPrefix(branch, "-") {
		return &RefusedError{What: fmt.Sprintf("use the branch %q", branch), Err: errors.New("it is no branch name")}
	}
	if branch == g.mainName() || strings.HasPrefix(branch, SavedPrefix) {
		return &RefusedError{What: "use the branch " + branch, Err: errors.New("it is not a task's")}
	}
	return nil
}

// remote returns the commits of branches on GitHub, by branch.
func (g *GitRepo) remote(ctx context.Context, patterns ...string) (map[string]string, error) {
	for i, p := range patterns {
		patterns[i] = "refs/heads/" + p
	}
	out, err := g.remoteGit(ctx, append([]string{"ls-remote", g.cfg.URL}, patterns...)...)
	if err != nil {
		return nil, err
	}
	heads := map[string]string{}
	for l := range strings.Lines(out) {
		if sha, ref, ok := strings.Cut(strings.TrimSpace(l), "\t"); ok {
			heads[strings.TrimPrefix(ref, "refs/heads/")] = sha
		}
	}
	return heads, nil
}

// SetCopy says what the server knows of the branch's work. See Copies.
func (g *GitRepo) SetCopy(branch, name, pushed string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.named[branch] = earlier{name, pushed}
}

// earlier is the copy the server names, and what was pushed last to the branch.
type earlier struct{ copy, pushed string }

// copyNumber says which of a branch's copies has this name: PushSaved numbers
// them. It is 0 for a name of anything else.
func copyNumber(name, branch string) int {
	rest, ok := strings.CutPrefix(name, SavedPrefix+branch)
	switch n, err := strconv.Atoi(strings.TrimPrefix(rest, "-")); {
	case !ok:
		return 0
	case rest == "":
		return 1
	case rest[0] == '-' && err == nil && n > 1:
		return n
	}
	return 0
}

// copyNames is what to ask GitHub for to see every copy of a branch's work.
func copyNames(branch string) []string {
	return []string{SavedPrefix + branch, SavedPrefix + branch + "-[0-9]*"}
}

// work returns the task's newest commit here. A runner that starts on an
// empty directory takes over what an earlier one left on GitHub: the branch,
// or the work it saved under another name when that goes on from the branch.
// It takes the copy the server names. Without a name it takes the newest, which
// has the highest number, because each attempt goes on from the last. What goes
// on from work that a person threw away is not taken.
func (g *GitRepo) work(ctx context.Context, branch string) (string, error) {
	sha, err := g.resolve(ctx, workRef(branch))
	if err != nil || sha != "" {
		return sha, err
	}
	heads, err := g.remote(ctx, append(copyNames(branch), branch)...)
	if err != nil {
		return "", err
	}
	out, err := g.git(ctx, opt{}, "for-each-ref", "--format=%(objectname)", rejectedRefs(branch))
	if err != nil {
		return "", err
	}
	rejected := strings.Fields(out)
	g.mu.Lock()
	named := g.named[branch]
	g.mu.Unlock()
	there := heads[branch]
	thrown := there == "" && named.pushed != ""
	var names []string
	for name, sha := range heads {
		if copyNumber(name, branch) > 0 && !slices.Contains(rejected, sha) && (name == named.copy || named.copy == "" && !thrown) {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(copyNumber(b, branch), copyNumber(a, branch)) })
	if there != "" {
		names = append(names, branch)
	}
	if len(names) == 0 {
		return "", nil
	}
	fetch := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", g.cfg.URL}
	var tx []string
	for i, name := range names {
		incoming := fmt.Sprintf("refs/worklode/incoming/%d/%s", i, esc(branch))
		fetch = append(fetch, "+refs/heads/"+name+":"+incoming)
		tx = append(tx, "delete "+incoming)
	}
	if _, err := g.remoteGit(ctx, fetch...); err != nil {
		return "", err
	}
	for _, name := range names {
		sha = heads[name]
		if there == "" {
			break
		}
		if ahead, err := g.isAncestor(ctx, there, sha); err != nil {
			return "", err
		} else if ahead {
			break // the branch itself at the latest
		}
	}
	if merged, err := g.isAncestor(ctx, sha, g.mainRef()); err != nil || merged {
		return "", err // it landed long ago
	}
	if thrown {
		// A commit that is not here is not in the copy either.
		if pushed, err := g.resolve(ctx, named.pushed); err != nil {
			return "", err
		} else if pushed != "" {
			if goesOn, err := g.isAncestor(ctx, pushed, sha); err != nil || goesOn {
				return "", err
			}
		}
	}
	if there != "" {
		tx = append(tx, "update "+pushedRef(branch)+" "+there)
	}
	sha, more, err := g.takeApart(ctx, branch, sha)
	if err != nil {
		return "", err
	}
	tx = append(append(tx, more...), "update "+workRef(branch)+" "+sha)
	return sha, g.refs(ctx, tx...)
}

// takeApart undoes gathered: it returns the commit the branch was at, and the
// changes that make the refs beside it again. Loose files and commits an agent
// gave up are kept, and are no part of the change.
func (g *GitRepo) takeApart(ctx context.Context, branch, sha string) (head string, tx []string, err error) {
	read := func(sha string) (subject, body, tree string, parents []string, err error) {
		out, err := g.git(ctx, opt{}, "log", "-1", "--format=%T%n%P%n%s%n%b", sha)
		if err != nil {
			return "", "", "", nil, err
		}
		part := strings.SplitN(out, "\n", 4)
		if len(part) != 4 {
			return "", "", "", nil, fmt.Errorf("git cannot read %s", short(sha))
		}
		return part[2], part[3], part[0], strings.Fields(part[1]), nil
	}
	subject, body, tree, parents, err := read(sha)
	if err != nil {
		return "", nil, err
	}
	if subject == besideSubject && len(parents) > 1 {
		below, _, same, up, err := read(parents[0])
		if err != nil {
			return "", nil, err
		}
		if same == tree { // else somebody else made it, and it holds more
			for _, o := range parents[1:] {
				ref := otherRefs(branch) + short(o)
				if strings.Contains(body, looseLine+o+"\n") {
					ref = snapshotRef(branch)
				}
				tx = append(tx, "update "+ref+" "+o)
			}
			sha, subject, parents = parents[0], below, up
		}
	}
	if subject == snapshotSubject && len(parents) == 1 {
		// The top of saved work is files nobody had committed.
		tx = append(tx, "update "+snapshotRef(branch)+" "+sha)
		sha = parents[0]
	}
	return sha, tx, nil
}

// refs changes refs, all or none.
func (g *GitRepo) refs(ctx context.Context, lines ...string) error {
	_, err := g.git(ctx, opt{stdin: "start\n" + strings.Join(lines, "\n") + "\nprepare\ncommit\n"}, "update-ref", "--stdin")
	return err
}

func (g *GitRepo) isAncestor(ctx context.Context, a, b string) (bool, error) {
	_, err := g.git(ctx, opt{}, "merge-base", "--is-ancestor", a, b)
	if gitexec.ExitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

// Begin readies branch for a new attempt at its task. See Beginner.
//
// What an earlier attempt left here counts only while GitHub still shows what
// the runner pushed last. A person who deleted the branch wants a new start,
// and one who pushed to it wants the next agent to go on from there.
func (g *GitRepo) Begin(ctx context.Context, branch string) error {
	if _, err := g.main(ctx, fetchEvery); err != nil {
		return err
	}
	if err := g.check(ctx, branch); err != nil {
		return err
	}
	// Somebody may have been told of the copy the last attempt left on GitHub.
	// It goes once the task has landed; see DropLanded.
	if err := g.refs(ctx, "delete "+copiedRef(branch), "delete "+copyingRef(branch)); err != nil {
		return err
	}
	head, err := g.resolve(ctx, workRef(branch))
	if err != nil || head == "" {
		return err
	}
	pushed, err := g.resolve(ctx, pushedRef(branch))
	if err != nil {
		return err
	}
	pushing, err := g.resolve(ctx, pushingRef(branch))
	if err != nil {
		return err
	}
	heads, err := g.remote(ctx, append(copyNames(branch), branch)...)
	if err != nil {
		return err
	}
	if there := heads[branch]; there == pushed || (there != "" && there == pushing) {
		return nil
	}
	if heads[branch] == "" {
		if err := g.reject(ctx, branch, heads); err != nil {
			return err
		}
	}
	out, err := g.git(ctx, opt{}, "for-each-ref", "--format=%(refname) %(objectname)",
		workRef(branch), snapshotRef(branch), pushedRef(branch), pushingRef(branch), otherRefs(branch))
	if err != nil {
		return err
	}
	tx := map[string]bool{}
	for l := range strings.Lines(out) {
		ref, sha, _ := strings.Cut(strings.TrimSpace(l), " ")
		tx["update "+keptRefs(branch)+short(sha)+" "+sha] = true
		tx["delete "+ref] = true
	}
	return g.refs(ctx, slices.Sorted(maps.Keys(tx))...)
}

// TakeUp makes sha the work on branch. See TakerUp.
func (g *GitRepo) TakeUp(ctx context.Context, branch, sha string) error {
	if err := g.Begin(ctx, branch); err != nil {
		return err
	}
	heads, err := g.remote(ctx, branch)
	if err != nil {
		return err
	}
	if heads[branch] != sha {
		return ErrHeadMoved
	}
	have, err := g.resolve(ctx, workRef(branch))
	if err != nil {
		return err
	}
	var tx []string
	if have != "" && have != sha {
		tx = append(tx, "update "+keptRefs(branch)+short(have)+" "+have)
	}
	incoming := "refs/worklode/incoming/0/" + esc(branch)
	if _, err := g.remoteGit(ctx, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", g.cfg.URL, "+refs/heads/"+branch+":"+incoming); err != nil {
		return err
	}
	if got, err := g.resolve(ctx, incoming); err != nil {
		return err
	} else if got != sha {
		return ErrHeadMoved
	}
	return g.refs(ctx, append(tx, "update "+workRef(branch)+" "+sha, "update "+pushedRef(branch)+" "+sha, "delete "+incoming)...)
}

// reject remembers every copy GitHub has of a branch's work, so that no agent
// goes on from them. They stay there: a report may name them, and what a person
// threw away never lands, so DropLanded keeps them too.
func (g *GitRepo) reject(ctx context.Context, branch string, heads map[string]string) error {
	fetch := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", g.cfg.URL}
	n := len(fetch)
	for name, sha := range heads {
		if copyNumber(name, branch) > 0 {
			fetch = append(fetch, "+refs/heads/"+name+":"+rejectedRefs(branch)+sha)
		}
	}
	if len(fetch) == n {
		return nil
	}
	_, err := g.remoteGit(ctx, fetch...)
	return err
}

// Prepare fills dir with a full clone on branch. See Repo.
func (g *GitRepo) Prepare(ctx context.Context, dir, branch string) error {
	start, err := g.main(ctx, fetchEvery)
	if err != nil {
		return err
	}
	if err := g.check(ctx, branch); err != nil {
		return err
	}
	from := g.mainRef()
	switch sha, err := g.work(ctx, branch); {
	case err != nil:
		return err
	case sha != "":
		from, start = workRef(branch), sha
	}
	snapshot, err := g.resolve(ctx, snapshotRef(branch))
	if err != nil {
		return err
	}
	if err := g.refs(ctx, "update "+begunRef(branch)+" "+start); err != nil {
		return err
	}

	in := opt{dir: dir}
	bare, err := filepath.Abs(g.cfg.Dir)
	if err != nil {
		return err
	}
	const unsaved = "refs/worklode/unsaved"
	def := g.mainName()
	fetch := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--update-head-ok", bare,
		"+" + g.mainRef() + ":refs/remotes/origin/" + def, "+" + from + ":refs/heads/" + branch}
	if snapshot != "" {
		fetch = append(fetch, "+"+snapshotRef(branch)+":"+unsaved)
	}
	steps := [][]string{
		{"init", "--quiet", "--template=", "--initial-branch=" + branch},
		{"config", "user.name", g.cfg.AuthorName},
		{"config", "user.email", g.cfg.AuthorEmail},
		// Tools find the project by this URL. It has no credential, and a push
		// has nowhere to go.
		{"config", "remote.origin.url", g.cfg.URL},
		{"config", "remote.origin.pushurl", "file:///nowhere"},
		{"config", "remote.origin.fetch", "+refs/heads/" + def + ":refs/remotes/origin/" + def},
		fetch,
		{"symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/" + def},
		{"reset", "--quiet", "--hard", start},
	}
	for _, args := range steps {
		if _, err := g.git(ctx, in, args...); err != nil {
			return err
		}
	}
	if snapshot == "" {
		return nil
	}
	if err := g.restore(ctx, in, start); err != nil {
		return err
	}
	_, err = g.git(ctx, in, "update-ref", "-d", unsaved)
	return err
}

// restore puts the files of a snapshot back as uncommitted changes.
func (g *GitRepo) restore(ctx context.Context, in opt, head string) error {
	const unsaved = "refs/worklode/unsaved"
	was, err := g.line(ctx, in, "rev-parse", unsaved+"^^{tree}")
	if err != nil {
		return err
	}
	is, err := g.line(ctx, in, "rev-parse", head+"^{tree}")
	if err != nil {
		return err
	}
	if was == is {
		_, err = g.git(ctx, in, "read-tree", "-u", "--reset", unsaved)
	} else {
		// The branch has been rebased since. Take the changes over, and leave
		// the agent the marks where they do not fit.
		_, err = g.git(ctx, in, "cherry-pick", "--no-commit", unsaved)
		if gitexec.ExitCode(err) == 1 {
			err = nil
		}
		if _, qerr := g.git(ctx, in, "cherry-pick", "--quit"); err == nil {
			err = qerr
		}
	}
	if err != nil {
		return err
	}
	_, err = g.git(ctx, in, "read-tree", "--reset", "HEAD")
	return err
}

// Push sends branch to GitHub. See Repo.
func (g *GitRepo) Push(ctx context.Context, branch string) (string, error) {
	if _, err := g.main(ctx, anyAge); err != nil {
		return "", err
	}
	if err := g.check(ctx, branch); err != nil {
		return "", err
	}
	sha, err := g.work(ctx, branch)
	if err != nil {
		return "", err
	}
	if sha == "" {
		return "", &RefusedError{What: "push " + branch, Err: errors.New("nothing was saved of it")}
	}
	if err := g.set(ctx, branch, sha); err != nil {
		return "", err
	}
	return sha, nil
}

// PutBack takes back the last push of a branch. See PutterBack.
func (g *GitRepo) PutBack(ctx context.Context, branch, sha string) error {
	if _, err := g.main(ctx, anyAge); err != nil {
		return err
	}
	if err := g.check(ctx, branch); err != nil {
		return err
	}
	known, err := g.resolve(ctx, sha)
	if err != nil {
		return err
	}
	if known == "" {
		return &RefusedError{What: "put " + branch + " back", Err: fmt.Errorf("commit %s is not here", sha)}
	}
	return g.set(ctx, branch, known)
}

// set moves a branch on GitHub to sha from the runner's own last push to it,
// and from nothing else.
func (g *GitRepo) set(ctx context.Context, branch, sha string) error {
	heads, err := g.remote(ctx, branch)
	if err != nil {
		return err
	}
	there := heads[branch]
	if there != sha {
		pushed, err := g.resolve(ctx, pushedRef(branch))
		if err != nil {
			return err
		}
		pushing, err := g.resolve(ctx, pushingRef(branch))
		if err != nil {
			return err
		}
		// There is no such thing as a branch that somebody else deleted being
		// free again: that was a decision too.
		if there != pushed && (there == "" || there != pushing) {
			return ErrHeadMoved
		}
		if err := g.refs(ctx, moving(pushedRef(branch), there, pushingRef(branch), sha)...); err != nil {
			return err
		}
		if err := g.push(ctx, branch, sha, branch, there); err != nil {
			return err
		}
	}
	return g.refs(ctx, "update "+pushedRef(branch)+" "+sha, "delete "+pushingRef(branch))
}

// moving writes down, before a push, what is on GitHub now and what will be.
// Whichever of the two is there later, it is known for the runner's own.
func moving(now, there, next, sha string) []string {
	tx := []string{"update " + next + " " + sha}
	if there != "" {
		tx = append(tx, "update "+now+" "+there)
	}
	return tx
}

// push sets name on GitHub from the commit expected there to sha, which is of
// the work on branch.
func (g *GitRepo) push(ctx context.Context, branch, sha, name, expected string) error {
	// The credential first: it must not leave this machine by a person's hand
	// either, and a change of a workflow may.
	if err := g.secretFree(ctx, branch, sha); err != nil {
		return err
	}
	if touched, err := g.touchesWorkflows(ctx, sha); err != nil {
		return err
	} else if touched {
		return ErrWorkflowChange
	}
	ref := "refs/heads/" + name
	out, err := g.remoteGit(ctx, "push", "--porcelain", "--no-verify", "--no-signed",
		"--force-with-lease="+ref+":"+expected, g.cfg.URL, sha+":"+ref)
	if err == nil {
		return nil
	}
	// The answer may have been lost on the way, or somebody was faster.
	if heads, rerr := g.remote(ctx, name); rerr == nil {
		switch heads[name] {
		case sha:
			return nil
		case expected:
		default:
			return ErrHeadMoved
		}
	}
	if i := strings.Index(out, "[remote rejected]"); i >= 0 {
		why, _, _ := strings.Cut(out[i:], "\n")
		if strings.Contains(why, "refusing to allow") && strings.Contains(why, "workflow") {
			return ErrWorkflowChange // GitHub's own rule for a credential like the runner's
		}
		return &RefusedError{What: "push " + name, Err: fmt.Errorf("GitHub refused it: %s: %w", why, err)}
	}
	return err
}

// File returns a file of the default branch. ok is false when there is none by
// that path. What a task's branch says about it does not count.
func (g *GitRepo) File(ctx context.Context, path string) (text string, ok bool, err error) {
	main, err := g.main(ctx, fetchEvery)
	if err != nil {
		return "", false, err
	}
	entry, err := g.git(ctx, opt{}, "ls-tree", "-z", "--full-tree", main, "--", path)
	if err != nil || entry == "" {
		return "", false, err
	}
	mode, rest, _ := strings.Cut(entry, " ")
	kind, rest, _ := strings.Cut(rest, " ")
	sha, name, _ := strings.Cut(strings.TrimSuffix(rest, "\x00"), "\t")
	if kind != "blob" || mode == "120000" || name != path {
		return "", false, fmt.Errorf("%s on the default branch is not a plain file", path)
	}
	text, err = g.git(ctx, opt{}, "cat-file", "blob", sha)
	return text, err == nil, err
}

// File is a file of the repository.
type File struct {
	Path string
	Text string
}

const (
	maxLock  = 16 << 20 // of one file that Files returns
	maxLocks = 64 << 20 // of all of them
)

// Files returns the files of the default branch whose paths match, as they are
// in the newest commit here and in the one that branch started from. A file
// that differs comes twice. What the branch itself says about them does not
// count, and a branch nobody has begun, or none, adds nothing.
func (g *GitRepo) Files(ctx context.Context, branch string, match func(path string) bool) ([]File, error) {
	main, err := g.main(ctx, anyAge)
	if err != nil {
		return nil, err
	}
	commits := []string{main}
	if branch != "" {
		from, err := g.resolve(ctx, workRef(branch))
		if err == nil && from == "" {
			from, err = g.resolve(ctx, begunRef(branch))
		}
		if err != nil {
			return nil, err
		}
		if from != "" {
			base, err := g.base(ctx, main, from)
			if err != nil {
				return nil, err
			}
			commits = append(commits, base)
		}
	}
	paths, sum := map[[2]string]bool{}, int64(0) // by blob and path
	blobs := map[string]bool{}
	for _, commit := range slices.Compact(commits) {
		out, err := g.git(ctx, opt{}, "ls-tree", "-r", "-l", "-z", "--full-tree", commit)
		if err != nil {
			return nil, err
		}
		for entry := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
			meta, path, _ := strings.Cut(entry, "\t")
			f := strings.Fields(meta) // mode, kind, blob, size
			if len(f) != 4 || (f[0] != "100644" && f[0] != "100755") || !match(path) {
				continue
			}
			size, err := strconv.ParseInt(f[3], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("git gives %s the size %q", path, f[3])
			}
			if size > maxLock {
				return nil, fmt.Errorf("%s has %d MiB, and the runner reads up to %d of one such file", path, size>>20, maxLock>>20)
			}
			if !blobs[f[2]] {
				blobs[f[2]] = true
				sum += size
			}
			paths[[2]string{f[2], path}] = true
		}
	}
	if sum > maxLocks {
		return nil, fmt.Errorf("they have %d MiB together, and the runner reads up to %d", sum>>20, maxLocks>>20)
	}
	text, err := g.blobs(ctx, slices.Collect(maps.Keys(blobs)))
	if err != nil {
		return nil, err
	}
	files := make([]File, 0, len(paths))
	for p := range paths {
		files = append(files, File{Path: p[1], Text: text[p[0]]})
	}
	slices.SortFunc(files, func(a, b File) int { return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Text, b.Text)) })
	return files, nil
}

// DefaultBranch is the name of the repository's default branch.
func (g *GitRepo) DefaultBranch(ctx context.Context) (string, error) {
	if _, err := g.main(ctx, anyAge); err != nil {
		return "", err
	}
	return g.mainName(), nil
}

// touchesWorkflows reports whether anything between the default branch and sha
// changes a workflow: the change as a whole, or any commit in it.
func (g *GitRepo) touchesWorkflows(ctx context.Context, sha string) (bool, error) {
	main, err := g.mainHere(ctx)
	if err != nil {
		return false, err
	}
	base, err := g.base(ctx, main, sha)
	if err != nil {
		return false, err
	}
	whole, err := g.git(ctx, opt{}, "diff", "--name-only", "--no-renames", "-z", base, sha)
	if err != nil {
		return false, err
	}
	// Of a merge, only what differs from every side was made in it.
	each, err := g.git(ctx, opt{}, "log", "--format=", "--name-only", "--no-renames", "-z", "--root", "--diff-merges=combined", sha, "--not", main)
	if err != nil {
		return false, err
	}
	for name := range strings.SplitSeq(whole+"\x00"+each, "\x00") {
		// Whatever takes the folder's place counts too.
		name = strings.ToLower(strings.TrimSpace(name))
		if name == ".github" || name == ".github/workflows" || strings.HasPrefix(name, ".github/workflows/") {
			return true, nil
		}
	}
	return false, nil
}

// Pack writes the task's work to files. See Repo.
func (g *GitRepo) Pack(ctx context.Context, branch, base string) error {
	main, err := g.main(ctx, anyAge)
	if err != nil {
		return err
	}
	if err := g.check(ctx, branch); err != nil {
		return err
	}
	sha, err := g.gathered(ctx, branch)
	if err != nil {
		return err
	}
	if sha == "" || sha == main {
		return &RefusedError{What: "pack the work of " + branch, Err: errors.New("nothing was saved of it")}
	}
	from, err := g.base(ctx, main, sha)
	if err != nil {
		return err
	}
	dir, remove, err := g.temp("pack")
	if err != nil {
		return err
	}
	defer remove()
	bundle, patch := filepath.Join(dir, "bundle"), filepath.Join(dir, "patch")
	if _, err := g.git(ctx, opt{}, "diff", "--binary", "--no-color", "--no-ext-diff", "--no-textconv", "--output="+patch, from, sha); err != nil {
		return err
	}
	if err := g.addBeside(ctx, branch, sha, main, patch); err != nil {
		return err
	}
	// The branch has its own name in the bundle, so that fetching it is plain.
	ref := "refs/heads/" + branch
	if err := g.refs(ctx, "update "+ref+" "+sha); err != nil {
		return err
	}
	_, err = g.git(ctx, opt{}, "bundle", "create", "--quiet", bundle, ref, "--not", main)
	if derr := g.refs(context.WithoutCancel(ctx), "delete "+ref); err == nil {
		err = derr
	}
	if err != nil {
		return err
	}
	for from, to := range map[string]string{bundle: base + ".bundle", patch: base + ".patch"} {
		if err := os.Rename(from, to); err != nil {
			return fmt.Errorf("keep the work of %s: %w", branch, err)
		}
	}
	return g.secretFree(ctx, branch, sha)
}

// addBeside puts the commits that are kept beside the branch at the end of a
// patch, as remarks: whoever reads it must see everything the bundle holds,
// and git apply must skip what is no part of the change.
func (g *GitRepo) addBeside(ctx context.Context, branch, sha, main, patch string) error {
	head, err := g.work(ctx, branch)
	if err != nil || head == sha {
		return err
	}
	parents, err := g.line(ctx, opt{}, "rev-parse", sha+"^@")
	if err != nil {
		return err
	}
	all := strings.Fields(parents)
	if len(all) < 2 {
		return nil
	}
	args := append([]string{"log", "--reverse", "--patch", "--no-color", "--no-ext-diff", "--no-textconv", "--diff-merges=first-parent"}, all[1:]...)
	text, err := g.git(ctx, opt{}, append(args, "--not", all[0], main)...)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(patch, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // the runner's own directory
	if err != nil {
		return err
	}
	var out strings.Builder
	out.WriteString("\n# Kept beside the branch, and no part of the change above:\n")
	for line := range strings.Lines(text) {
		out.WriteString("# " + strings.TrimSuffix(line, "\n") + "\n")
	}
	_, err = f.WriteString(out.String())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// snapshotSubject is the first line of the commit PushSaved makes of files
// nobody had committed. work recognises it.
const snapshotSubject = "Uncommitted work, kept by the runner"

// besideSubject is the first line of the commit that holds a branch together
// with what is kept beside it. looseLine names the one of its parents that is
// files nobody had committed, when they do not fit on the branch any more.
const (
	besideSubject = "Work beside the branch, kept by the runner"
	looseLine     = "Uncommitted files: "
)

// PushSaved keeps the task's work on GitHub under another name. See Repo.
func (g *GitRepo) PushSaved(ctx context.Context, branch string) (string, error) {
	if _, err := g.main(ctx, anyAge); err != nil {
		return "", err
	}
	if err := g.check(ctx, branch); err != nil {
		return "", err
	}
	sha, err := g.gathered(ctx, branch)
	if err != nil {
		return "", err
	}
	if sha == "" {
		return "", &RefusedError{What: "keep the work of " + branch, Err: errors.New("nothing was saved of it")}
	}
	heads, err := g.remote(ctx, copyNames(branch)...)
	if err != nil {
		return "", err
	}
	copied, err := g.copies(ctx, branch)
	if err != nil {
		return "", err
	}
	// This attempt's own copy is replaced by a newer one. An earlier night's
	// report may name any other, so that is only ever added to.
	for n := 1; ; n++ {
		name := SavedPrefix + branch
		if n > 1 {
			name = fmt.Sprintf("%s-%d", name, n)
		}
		there := heads[name]
		if there == sha && !copied[sha] {
			return name, nil
		}
		if there != "" && !copied[there] {
			if known, _ := g.resolve(ctx, there); known == "" {
				continue
			}
			if older, err := g.isAncestor(ctx, there, sha); err != nil {
				return "", err
			} else if !older {
				continue
			}
			return name, g.push(ctx, branch, sha, name, there)
		}
		if err := g.refs(ctx, moving(copiedRef(branch), there, copyingRef(branch), sha)...); err != nil {
			return "", err
		}
		if there != sha {
			if err := g.push(ctx, branch, sha, name, there); err != nil {
				return "", err
			}
		}
		return name, g.refs(ctx, "update "+copiedRef(branch)+" "+sha, "delete "+copyingRef(branch))
	}
}

// copies returns the commits this attempt has put under another name. The last
// one may not have arrived.
func (g *GitRepo) copies(ctx context.Context, branch string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, ref := range []string{copiedRef(branch), copyingRef(branch)} {
		sha, err := g.resolve(ctx, ref)
		if err != nil {
			return nil, err
		}
		if sha != "" {
			out[sha] = true
		}
	}
	return out, nil
}

// DropSaved removes this attempt's copy from GitHub. See Repo.
func (g *GitRepo) DropSaved(ctx context.Context, branch string) error {
	if _, err := g.main(ctx, anyAge); err != nil {
		return err
	}
	if err := g.check(ctx, branch); err != nil {
		return err
	}
	copied, err := g.copies(ctx, branch)
	if err != nil || len(copied) == 0 {
		return err
	}
	heads, err := g.remote(ctx, append(copyNames(branch), branch)...)
	if err != nil {
		return err
	}
	if work, err := g.resolve(ctx, workRef(branch)); err != nil {
		return err
	} else if heads[branch] != work {
		return ErrHeadMoved
	}
	for name, sha := range heads {
		if !copied[sha] || name == branch {
			continue
		}
		ref := "refs/heads/" + name
		if _, err := g.remoteGit(ctx, "push", "--porcelain", "--no-verify", "--force-with-lease="+ref+":"+sha, g.cfg.URL, ":"+ref); err != nil {
			return err
		}
	}
	return g.refs(ctx, "delete "+copiedRef(branch), "delete "+copyingRef(branch))
}

// gathered returns one commit from which everything kept of the task can be
// reached. It is the same commit every time for the same work.
func (g *GitRepo) gathered(ctx context.Context, branch string) (string, error) {
	head, err := g.work(ctx, branch)
	if err != nil {
		return "", err
	}
	snapshot, err := g.resolve(ctx, snapshotRef(branch))
	if err != nil {
		return "", err
	}
	out, err := g.git(ctx, opt{}, "for-each-ref", "--format=%(objectname)", otherRefs(branch))
	if err != nil {
		return "", err
	}
	others := strings.Fields(out)
	if snapshot == "" && len(others) == 0 {
		return head, nil
	}
	if head == "" {
		if head, err = g.resolve(ctx, g.mainRef()); err != nil {
			return "", err
		}
	}
	loose := ""
	if snapshot != "" {
		was, err := g.line(ctx, opt{}, "rev-parse", snapshot+"^^{tree}")
		if err != nil {
			return "", err
		}
		is, err := g.line(ctx, opt{}, "rev-parse", head+"^{tree}")
		if err != nil {
			return "", err
		}
		if was == is {
			// The usual case: the files belong right on top of the branch.
			if head, err = g.join(ctx, snapshot, []string{head}, g.runnerText(branch, snapshotSubject)); err != nil {
				return "", err
			}
		} else {
			loose, others = snapshot, append([]string{snapshot}, others...)
		}
	}
	parents := []string{head}
	for _, o := range others {
		if in, err := g.isAncestor(ctx, o, head); err != nil {
			return "", err
		} else if !in {
			parents = append(parents, o)
		}
	}
	if len(parents) == 1 {
		return head, nil
	}
	msg := besideSubject
	if slices.Contains(parents, loose) {
		msg += "\n\n" + looseLine + loose
	}
	return g.join(ctx, head, parents, g.runnerText(branch, msg))
}

// runnerText is the message of a commit the runner makes for a branch itself.
func (g *GitRepo) runnerText(branch, msg string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return run.CommitText(msg, g.trailers[branch])
}

// join makes a commit with the files and the date of one commit on top of
// others.
func (g *GitRepo) join(ctx context.Context, files string, parents []string, msg string) (string, error) {
	date, err := g.line(ctx, opt{}, "log", "-1", "--format=%ct +0000", files)
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", files + "^{tree}", "-m", msg}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	return g.line(ctx, opt{env: []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}}, args...)
}

// Rebase moves branch onto the newest default branch. See Repo.
func (g *GitRepo) Rebase(ctx context.Context, branch string) (string, error) {
	onto, err := g.main(ctx, 0)
	if err != nil {
		return "", err
	}
	if err := g.check(ctx, branch); err != nil {
		return "", err
	}
	head, err := g.work(ctx, branch)
	if err != nil {
		return "", err
	}
	if head == "" {
		return "", &RefusedError{What: "rebase " + branch, Err: errors.New("nothing was saved of it")}
	}
	if done, err := g.isAncestor(ctx, onto, head); err != nil || done {
		return head, err
	}
	dir, remove, err := g.temp("rebase")
	if err != nil {
		return "", err
	}
	defer remove()
	tree := filepath.Join(dir, "tree")
	if _, err := g.git(ctx, opt{}, "worktree", "add", "--quiet", "--detach", tree, head); err != nil {
		return "", err
	}
	defer func() { _, _ = g.git(context.WithoutCancel(ctx), opt{}, "worktree", "remove", "--force", tree) }()
	// The commit dates stay, so that doing it again after a kill gives the
	// same commits.
	if _, err := g.git(ctx, opt{dir: tree}, "rebase", "--quiet", "--no-autosquash", "--no-autostash", "--committer-date-is-author-date", onto); err != nil {
		left, lerr := g.line(ctx, opt{dir: tree}, "diff", "--name-only", "--diff-filter=U")
		if lerr == nil && left != "" {
			return "", ErrConflict
		}
		return "", err
	}
	sha, err := g.line(ctx, opt{dir: tree}, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if sha == onto {
		// Everything in it is on the default branch already. An empty pull
		// request helps nobody, and a person can say why that is.
		return "", &RefusedError{What: "rebase " + branch, Err: errors.New("nothing of the change is left on top of the default branch")}
	}
	return sha, g.refs(ctx, "update "+keptRefs(branch)+short(head)+" "+head, "update "+workRef(branch)+" "+sha+" "+head)
}
