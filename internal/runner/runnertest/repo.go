package runnertest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Commit is a commit of the pretend git: a message and the files it writes.
type Commit struct {
	Msg   string            `json:"msg"`
	Files map[string]string `json:"files"`
}

// Work is a branch: commits on top of the default branch as it was, and files
// nobody has committed.
type Work struct {
	Base    int               `json:"base"` // how many commits the default branch had
	Commits []Commit          `json:"commits"`
	Loose   map[string]string `json:"loose,omitempty"`
}

func hash(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:20])
}

func (w Work) sha() string { return hash([]any{w.Base, w.Commits}) }

func (w Work) files() map[string]string {
	out := map[string]string{}
	for _, c := range w.Commits {
		maps.Copy(out, c.Files)
	}
	return out
}

const workFile = "work.json"

func readWork(dir string) (Work, error) {
	var w Work
	b, err := os.ReadFile(filepath.Join(dir, workFile)) //nolint:gosec // a test's own directory
	if err != nil {
		return w, err
	}
	return w, json.Unmarshal(b, &w)
}

func edit(dir string, fn func(*Work)) {
	w, err := readWork(dir)
	if err != nil {
		panic(err)
	}
	fn(&w)
	b, err := json.Marshal(w)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, workFile), b, 0o600)
	}
	if err != nil {
		panic(err)
	}
}

// Write is an agent changing a file in its workspace without committing it.
func Write(dir, name, text string) {
	edit(dir, func(w *Work) {
		if w.Loose == nil {
			w.Loose = map[string]string{}
		}
		w.Loose[name] = text
	})
}

// CommitAll is an agent committing everything it has written.
func CommitAll(dir, msg string) {
	edit(dir, func(w *Work) {
		w.Commits = append(w.Commits, Commit{Msg: msg, Files: w.Loose})
		w.Loose = nil
	})
}

// Move is an agent putting its change on top of the newest default branch.
func Move(dir string, remote *Remote) {
	edit(dir, func(w *Work) { w.Base = remote.length() })
}

func bundle(dir string, w io.Writer) error {
	b, err := os.ReadFile(filepath.Join(dir, workFile)) //nolint:gosec // a test's own directory
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// Origin is the repository on GitHub, as Hub needs it.
type Origin interface {
	Head(branch string) string // empty when there is no such branch
	// Arrived is when a commit came to a branch, the last time that it did.
	Arrived(branch, sha string) time.Time
	Main() string
	Behind(sha string) bool
	// Since are the files that changed on the default branch since sha left it.
	Since(sha string) []string
	Conflicts(sha string) bool
	// Merge puts the change that ends in sha on the default branch, and
	// returns its commit there.
	Merge(sha, title string) string
	// Files are what a branch adds, by name.
	Files(branch string) map[string]string
	// At is what a commit adds, whatever has become of its branch.
	At(sha string) map[string]string
	Delete(branch string)
}

// Remote is an Origin for the pretend git.
type Remote struct {
	NoDelete bool // GitHub refuses to delete a branch
	NoBack   bool // GitHub refuses to put a branch back to an older commit
	Now      func() time.Time

	mu       sync.Mutex
	main     []Commit
	branches map[string]Work
	known    map[string]Work
	pushes   []string
	arrived  map[string]time.Time // by branch and commit
}

var _ Origin = (*Remote)(nil)

// NewRemote returns a repository with one commit.
func NewRemote() *Remote {
	return &Remote{main: []Commit{{Msg: "Start"}}, branches: map[string]Work{}, known: map[string]Work{}, arrived: map[string]time.Time{}, Now: time.Now}
}

// Land puts somebody else's commit on the default branch.
func (r *Remote) Land(c Commit) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.main = append(r.main, c)
}

// PushAs is somebody else pushing to a branch.
func (r *Remote) PushAs(branch string, c Commit) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := clone(r.branches[branch])
	w.Commits = append(w.Commits, c)
	r.put(branch, w)
}

func (r *Remote) put(branch string, w Work) {
	r.branches[branch], r.known[w.sha()] = w, w
	r.pushes = append(r.pushes, branch+" "+w.sha())
	r.arrived[branch+" "+w.sha()] = r.Now()
}

// Arrived is for Origin.
func (r *Remote) Arrived(branch, sha string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.arrived[branch+" "+sha]
}

// Pushes returns every change of a branch, as "branch commit".
func (r *Remote) Pushes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.pushes)
}

// Files returns what a branch holds on top of the default branch.
func (r *Remote) Files(branch string) map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.branches[branch].files()
}

// Titles returns the commits on the default branch.
func (r *Remote) Titles() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.main {
		out = append(out, c.Msg)
	}
	return out
}

func (r *Remote) length() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.main)
}

// copyName is the nth name that a copy of a branch may have.
func copyName(branch string, n int) string {
	name := runner.SavedPrefix + branch
	if n > 1 {
		name += fmt.Sprintf("-%d", n)
	}
	return name
}

// copies returns the names of the copies there are, oldest first.
func (r *Remote) copies(branch string) (names []string) {
	for n := 1; n < 10; n++ {
		if _, ok := r.branches[copyName(branch, n)]; ok {
			names = append(names, copyName(branch, n))
		}
	}
	return names
}

// holds reports whether every commit of old is in w too.
func (w Work) holds(old Work) bool {
	return !slices.ContainsFunc(old.Commits, func(c Commit) bool {
		return !slices.ContainsFunc(w.Commits, func(o Commit) bool { return hash(o) == hash(c) })
	})
}

const uncommitted = "Uncommitted work"

// left is what a runner on another machine left of a branch.
func (r *Remote) left(branch string) Work {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := append([]string{branch}, r.copies(branch)...)
	w, ok := r.branches[names[len(names)-1]]
	if !ok {
		return Work{Base: len(r.main)}
	}
	w = clone(w)
	if n := len(w.Commits) - 1; n >= 0 && w.Commits[n].Msg == uncommitted {
		w.Loose, w.Commits = w.Commits[n].Files, w.Commits[:n]
	}
	return w
}

// Head is for Origin.
func (r *Remote) Head(branch string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if w, ok := r.branches[branch]; ok {
		return w.sha()
	}
	return ""
}

// Delete is for Origin.
func (r *Remote) Delete(branch string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.branches, branch)
}

// Main is for Origin.
func (r *Remote) Main() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return hash(r.main)
}

// Behind is for Origin.
func (r *Remote) Behind(sha string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.known[sha].Base < len(r.main)
}

// Since is for Origin.
func (r *Remote) Since(sha string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []string{}
	for _, c := range r.main[r.known[sha].Base:] {
		out = append(out, slices.Sorted(maps.Keys(c.Files))...)
	}
	return out
}

// Conflicts is for Origin.
func (r *Remote) Conflicts(sha string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conflicts(r.known[sha])
}

func (r *Remote) conflicts(w Work) bool {
	mine := w.files()
	for _, c := range r.main[w.Base:] {
		for name, text := range c.Files {
			if got, ok := mine[name]; ok && got != text {
				return true
			}
		}
	}
	return false
}

// Merge is for Origin.
func (r *Remote) Merge(sha, title string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.main = append(r.main, Commit{Msg: title, Files: r.known[sha].files()})
	return hash(r.main)
}

// Repo is a runner.Repo for the pretend git. It keeps everything in memory, as
// a disk would keep it, so it can be given to the next runner.
type Repo struct {
	*Calls
	Remote *Remote
	// Refuses says why a loose file is not taken over; empty when it is.
	Refuses func(name, text string) string

	mu     sync.Mutex
	work   map[string]Work
	begun  map[string]string
	pushed map[string]string
	copied map[string]string // by the branch it is a copy of
	named  map[string][2]string
	lines  map[string][]string
}

var (
	_ runner.Repo       = (*Repo)(nil)
	_ runner.Unseen     = (*Repo)(nil)
	_ runner.PutterBack = (*Repo)(nil)
)

// NewRepo returns an empty repository of the runner's own.
func NewRepo(calls *Calls, remote *Remote) *Repo {
	return &Repo{Calls: calls, Remote: remote, work: map[string]Work{}, begun: map[string]string{}, pushed: map[string]string{}, copied: map[string]string{},
		named: map[string][2]string{}, lines: map[string][]string{}}
}

// SetCopy is for runner.Copies. The pretend git has one copy of each branch, so
// the name is only written down.
func (r *Repo) SetCopy(branch, name, pushed string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.named[branch] = [2]string{name, pushed}
}

// Named is what SetCopy was told last.
func (r *Repo) Named(branch string) (name, pushed string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.named[branch][0], r.named[branch][1]
}

// SetTrailers is for runner.Trailers. They are only written down.
func (r *Repo) SetTrailers(branch string, lines []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines[branch] = lines
}

// Lines is what SetTrailers was told last.
func (r *Repo) Lines(branch string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lines[branch]
}

func (r *Repo) do(name string, fn func() error) error {
	return r.Do(name, func() error {
		r.mu.Lock()
		defer r.mu.Unlock()
		return fn()
	})
}

// Prepare is for runner.Repo.
func (r *Repo) Prepare(_ context.Context, dir, branch string) error {
	return r.do("repo.Prepare", func() error {
		w, ok := r.work[branch]
		if !ok {
			if w = r.Remote.left(branch); len(w.Commits)+len(w.Loose) > 0 {
				r.work[branch], r.pushed[branch] = w, r.Remote.Head(branch)
			}
		}
		b, err := json.Marshal(w)
		if err != nil {
			return err
		}
		r.begun[branch] = w.sha()
		return os.WriteFile(filepath.Join(dir, workFile), b, 0o600)
	})
}

// TakeUp is for runner.TakerUp.
func (r *Repo) TakeUp(_ context.Context, branch, sha string) error {
	return r.do("repo.TakeUp", func() error {
		if r.Remote.Head(branch) != sha {
			return runner.ErrHeadMoved
		}
		r.Remote.mu.Lock()
		defer r.Remote.mu.Unlock()
		r.work[branch], r.pushed[branch] = clone(r.Remote.branches[branch]), sha
		return nil
	})
}

func (r *Repo) saved(branch string) runner.Saved {
	w := r.work[branch]
	s := runner.Saved{SHA: w.sha(), Changed: len(w.Commits) > 0}
	if len(w.Loose) > 0 {
		s.Snapshot = hash(w)
	}
	return s
}

// Save is for runner.Repo.
func (r *Repo) Save(_ context.Context, branch, bundle string) (s runner.Saved, err error) {
	err = r.do("repo.Save", func() error {
		b, err := os.ReadFile(bundle) //nolint:gosec // a test's own directory
		if err != nil {
			return err
		}
		var w Work
		if err := json.Unmarshal(b, &w); err != nil {
			return &runner.RefusedError{What: "read the bundle", Err: err}
		}
		why := ""
		for name, text := range w.Loose {
			if r.Refuses != nil && why == "" {
				why = r.Refuses(name, text)
			}
		}
		if why != "" {
			w.Loose, why = nil, "its uncommitted files ("+why+")"
		}
		r.work[branch] = w
		s = r.saved(branch)
		s.Left, s.Added = why, w.sha() != r.begun[branch]
		return nil
	})
	return s, err
}

// HiddenAddress is kept back like one that runner.Secrets was told to hide.
const HiddenAddress = "ann@made-up.example"

// secret is a Worklode token, or the hidden address, in what a push would add.
func secret(w Work) error {
	for name, text := range w.files() {
		if strings.Contains(text, "wl_") {
			return &runner.SecretError{Where: "the file " + name, What: "a Worklode token"}
		}
		if strings.Contains(text, HiddenAddress) {
			return &runner.SecretError{Where: "the file " + name, What: "the e-mail address of an account"}
		}
	}
	return nil
}

func workflows(w Work) bool {
	return slices.ContainsFunc(slices.Collect(maps.Keys(w.files())), func(n string) bool { return strings.HasPrefix(n, ".github/workflows/") })
}

// Push is for runner.Repo.
func (r *Repo) Push(_ context.Context, branch string) (sha string, err error) {
	err = r.do("repo.Push", func() error {
		w := r.work[branch]
		there := r.Remote.Head(branch)
		switch {
		case secret(w) != nil:
			return secret(w)
		case workflows(w):
			return runner.ErrWorkflowChange
		case there == w.sha():
		case there != r.pushed[branch]:
			return runner.ErrHeadMoved
		default:
			r.Remote.mu.Lock()
			r.Remote.put(branch, Work{Base: w.Base, Commits: w.Commits})
			r.Remote.mu.Unlock()
		}
		sha = w.sha()
		r.pushed[branch] = sha
		return nil
	})
	return sha, err
}

// PutBack is for runner.PutterBack.
func (r *Repo) PutBack(_ context.Context, branch, sha string) error {
	return r.do("repo.PutBack", func() error {
		there := r.Remote.Head(branch)
		r.Remote.mu.Lock()
		defer r.Remote.mu.Unlock()
		w, ok := r.Remote.known[sha]
		switch {
		case !ok:
			return &runner.RefusedError{What: "put the branch back", Err: errors.New("the commit is not here")}
		case there == sha:
		case there != r.pushed[branch]:
			return runner.ErrHeadMoved
		case r.Remote.NoBack:
			return &runner.RefusedError{What: "push " + branch, Err: errors.New("[remote rejected] (protected branch hook declined)")}
		default:
			r.Remote.put(branch, w)
		}
		r.pushed[branch] = sha
		return nil
	})
}

// whole is the work on a branch with what was not committed.
func (r *Repo) whole(branch string) Work {
	w := clone(r.work[branch])
	if len(w.Loose) > 0 {
		w.Commits = append(w.Commits, Commit{Msg: uncommitted, Files: w.Loose})
		w.Loose = nil
	}
	return w
}

// PushSaved is for runner.Repo.
func (r *Repo) PushSaved(_ context.Context, branch string) (name string, err error) {
	err = r.do("repo.PushSaved", func() error {
		w := r.whole(branch)
		if err := secret(w); err != nil {
			return err
		}
		if workflows(w) {
			return runner.ErrWorkflowChange
		}
		r.Remote.mu.Lock()
		defer r.Remote.mu.Unlock()
		var there string
		for n := 1; ; n++ {
			name = copyName(branch, n)
			old, ok := r.Remote.branches[name]
			if there = ""; !ok {
				break
			}
			// A copy that another attempt or runner made is only ever added to.
			if there = old.sha(); there == r.copied[branch] || w.holds(old) {
				break
			}
		}
		if there != w.sha() {
			r.Remote.put(name, w)
		}
		// What another attempt began is not this one's to drop.
		if there == "" || there == r.copied[branch] {
			r.copied[branch] = w.sha()
		}
		return nil
	})
	return name, err
}

// DropSaved is for runner.Repo.
func (r *Repo) DropSaved(_ context.Context, branch string) error {
	return r.do("repo.DropSaved", func() error {
		r.Remote.mu.Lock()
		defer r.Remote.mu.Unlock()
		if there, ok := r.Remote.branches[branch]; !ok || there.sha() != r.work[branch].sha() {
			return runner.ErrHeadMoved
		}
		for _, name := range r.Remote.copies(branch) {
			if r.Remote.branches[name].sha() == r.copied[branch] {
				delete(r.Remote.branches, name)
			}
		}
		delete(r.copied, branch)
		return nil
	})
}

// SavedCopies is for runner.LandedCopies.
func (r *Repo) SavedCopies(context.Context) (names []string, err error) {
	err = r.do("repo.SavedCopies", func() error {
		r.Remote.mu.Lock()
		defer r.Remote.mu.Unlock()
		for name := range r.Remote.branches {
			if strings.HasPrefix(name, runner.SavedPrefix) {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		return nil
	})
	return names, err
}

// DropLanded is for runner.LandedCopies.
func (r *Repo) DropLanded(_ context.Context, branch, head, _ string) (out runner.Dropped, err error) {
	err = r.do("repo.DropLanded", func() error {
		r.Remote.mu.Lock()
		defer r.Remote.mu.Unlock()
		landed := slices.Concat(r.Remote.main, r.Remote.known[head].Commits)
		names := r.Remote.copies(branch)
		if tip, ok := r.Remote.branches[branch]; ok && tip.sha() != head {
			names = append(names, branch)
		}
		for _, name := range names {
			more, tip := false, r.Remote.branches[name].sha()
			for _, c := range r.Remote.branches[name].Commits {
				for file, text := range c.Files {
					more = more || !slices.ContainsFunc(landed, func(l Commit) bool { got, ok := l.Files[file]; return ok && got == text })
				}
			}
			if name == branch && (!more || slices.ContainsFunc(out.More, func(c string) bool { return r.Remote.branches[c].sha() == tip })) {
				continue
			}
			switch {
			case more:
				out.More = append(out.More, name)
			case r.Remote.NoDelete:
				out.Stuck, out.Why = append(out.Stuck, name), "its credential may not (403)"
			default:
				delete(r.Remote.branches, name)
				out.Gone = append(out.Gone, name)
			}
		}
		return nil
	})
	return out, err
}

// Pack is for runner.Repo.
func (r *Repo) Pack(_ context.Context, branch, base string) error {
	return r.do("repo.Pack", func() error {
		b, err := json.Marshal(r.work[branch])
		if err != nil {
			return err
		}
		for _, end := range []string{".bundle", ".patch"} {
			if err := os.WriteFile(base+end, b, 0o600); err != nil {
				return err
			}
		}
		return secret(r.whole(branch))
	})
}

// Rebase is for runner.Repo.
func (r *Repo) Rebase(_ context.Context, branch string) (sha string, err error) {
	err = r.do("repo.Rebase", func() error {
		w := r.work[branch]
		r.Remote.mu.Lock()
		defer r.Remote.mu.Unlock()
		if r.Remote.conflicts(w) {
			return runner.ErrConflict
		}
		w.Base = len(r.Remote.main)
		r.work[branch] = w
		sha = w.sha()
		return nil
	})
	return sha, err
}

// Diff is for runner.Repo.
func (r *Repo) Diff(_ context.Context, branch string) (d run.Diff, err error) {
	err = r.do("repo.Diff", func() error {
		w, ok := r.work[branch]
		if !ok {
			return errors.New("nothing was saved")
		}
		d = diffOf(w)
		return nil
	})
	return d, err
}

// Since is for runner.Unseen.
func (r *Repo) Since(_ context.Context, branch, shown, at string) (was, now, fresh run.Diff, err error) {
	err = r.do("repo.Since", func() error {
		w, ok := r.work[branch]
		if !ok {
			return errors.New("nothing was saved")
		}
		r.Remote.mu.Lock()
		old := r.Remote.known[shown]
		if at != "" {
			w = r.Remote.known[at]
		}
		r.Remote.mu.Unlock()
		was, now = diffOf(old), diffOf(w)
		for _, f := range now.Files {
			if text, ok := old.files()[f.Path]; !ok || text != f.New {
				fresh.Files = append(fresh.Files, f)
			}
		}
		return nil
	})
	return was, now, fresh, err
}

func diffOf(w Work) (d run.Diff) {
	files := w.files()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		d.Files = append(d.Files, run.DiffFile{Path: name, Status: "A", Added: strings.Split(files[name], "\n"), New: files[name], Whole: true})
	}
	return d
}

func (w Work) String() string { return fmt.Sprintf("%d+%v+%v", w.Base, w.Commits, w.Loose) }
