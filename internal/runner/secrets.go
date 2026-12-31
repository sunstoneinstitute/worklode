package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
)

// An agent holds a token for its task, and can write it into a file, a commit
// message or the text of its pull request without meaning to. Everything on
// GitHub is read by many, so nothing leaves this machine before it was looked
// through. This finds accidents. An agent that wants to hide a token can.

// SecretError means that what was to be pushed holds a credential. Such work
// goes to a person as files, like a change to the workflows.
type SecretError struct {
	Where string // the file, or the commit whose text it is in
	What  string // what kind of credential
}

func (e *SecretError) Error() string { return e.Where + " holds " + e.What }

// credential is one format. What it matches begins with one of its prefixes,
// which are looked for first: that is many times faster than the expression.
type credential struct {
	what     string
	prefixes []string
	match    *regexp.Regexp
}

var credentials = []credential{
	{"a Worklode token", []string{"wl_"}, regexp.MustCompile(`^wl_[0-9a-f]{40}`)},
	{"an agent's key for the model", []string{"wlmeter-"}, regexp.MustCompile(`^wlmeter-[0-9a-f]{32,}`)},
	{"a GitHub token", []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"}, regexp.MustCompile(`^gh[pousr]_[A-Za-z0-9_]{30,}`)},
	{"a GitHub token", []string{"github_pat_"}, regexp.MustCompile(`^github_pat_[A-Za-z0-9_]{40,}`)},
	{"a model provider's key", []string{"sk-ant-"}, regexp.MustCompile(`^sk-ant-[A-Za-z0-9_-]{30,}`)},
	// Only with a key in it: the first line alone is in many tests and manuals.
	{"a private key", []string{"-----BEGIN "}, regexp.MustCompile(`^-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----(?:\s|\\[nr])*([A-Za-z0-9+/]{40,})`)},
}

// maxCredential is how much of a credential is compared.
const maxCredential = 512

// Secrets finds credentials in what is about to leave the machine: everything
// with the format of one, and the values that it was made with. Nil finds the
// formats.
type Secrets struct {
	mu    sync.RWMutex
	exact []known
}

type known struct{ value, what string }

// NewSecrets returns a Secrets that also knows the values this machine holds.
// Of one with several lines, like a private key, each long line counts.
func NewSecrets(values ...string) *Secrets {
	s := &Secrets{}
	for _, v := range values {
		for l := range strings.Lines(v) {
			if l = strings.TrimSpace(l); len(l) >= 16 && !strings.HasPrefix(l, "-----") {
				s.exact = append(s.exact, known{l[:min(len(l), maxCredential)], "a credential of this machine"})
			}
		}
	}
	return s
}

// Hide adds a value that is no credential and must not leave this machine
// either, with what it is.
func (s *Secrets) Hide(value, what string) {
	if value == "" || len(value) > maxCredential {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exact = append(s.exact, known{value, what})
}

// find calls hit for every credential in b, with what it is and where its value
// stands. Of a private key the value is its first line.
func (s *Secrets) find(b []byte, hit func(what string, from, to int)) {
	for _, c := range credentials {
		for _, prefix := range c.prefixes {
			for at := 0; ; {
				i := bytes.Index(b[at:], []byte(prefix))
				if i < 0 {
					break
				}
				at += i
				m := c.match.FindSubmatchIndex(b[at:min(len(b), at+maxCredential)])
				if m == nil {
					at += len(prefix)
					continue
				}
				hit(c.what, at+m[len(m)-2], at+m[len(m)-1])
				at += m[1]
			}
		}
	}
	if s == nil {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, v := range s.exact {
		for at := 0; ; at += len(v.value) {
			i := bytes.Index(b[at:], []byte(v.value))
			if i < 0 {
				break
			}
			at += i
			hit(v.what, at, at+len(v.value))
		}
	}
}

// Blank puts *** in the place of every credential in text.
func (s *Secrets) Blank(text string) string {
	type span struct{ from, to int }
	var spans []span
	s.find([]byte(text), func(_ string, from, to int) { spans = append(spans, span{from, to}) })
	slices.SortFunc(spans, func(a, b span) int { return a.from - b.from })
	var out strings.Builder
	at := 0
	for _, p := range spans {
		if p.from >= at {
			out.WriteString(text[at:p.from] + "***")
		}
		at = max(at, p.to)
	}
	return out.String() + text[at:]
}

// blankLauncher takes the credentials out of everything the agents say.
type blankLauncher struct {
	Launcher
	secrets *Secrets
}

func (l *blankLauncher) List(ctx context.Context, runID int64) ([]Status, error) {
	boxes, err := l.Launcher.List(ctx, runID)
	boxes = slices.Clone(boxes)
	for i := range boxes {
		if boxes[i].Result == nil {
			continue
		}
		r := *boxes[i].Result
		r.Title, r.Body, r.Note = l.secrets.Blank(r.Title), l.secrets.Blank(r.Body), l.secrets.Blank(r.Note)
		boxes[i].Result = &r
	}
	return boxes, err
}

// mayNotLeave reports whether err says that no machine may push the work.
func mayNotLeave(err error) bool {
	var s *SecretError
	return errors.Is(err, ErrWorkflowChange) || errors.As(err, &s)
}

// objects reads what git cat-file --batch writes, with the header
// "type size name", and looks through each object as it comes.
type objects struct {
	secrets *Secrets
	hit     func(value []byte, e SecretError)

	head  []byte // a header that is not complete
	where string // the object that is being read
	left  int64  // how much of it, and of the line end after it, is to come
	tail  []byte // its last bytes, which may be the beginning of a credential
}

func (o *objects) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 {
		if o.left == 0 {
			i := bytes.IndexByte(b, '\n')
			if i < 0 {
				o.head = append(o.head, b...)
				return n, nil
			}
			f := strings.SplitN(string(append(o.head, b[:i]...)), " ", 3)
			o.head, b = o.head[:0], b[i+1:]
			if len(f) < 2 {
				return 0, errors.New("git names no object")
			}
			size, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				return 0, fmt.Errorf("git cannot read an object: %s", strings.Join(f, " "))
			}
			o.left, o.tail = size+1, o.tail[:0]
			switch {
			case f[0] == "commit":
				o.where = "the text of a commit"
			case len(f) == 3 && f[2] != "":
				o.where = "the file " + strconv.Quote(f[2])
			default:
				o.where = "the name of a file"
			}
			continue
		}
		part := b[:min(int64(len(b)), o.left)]
		b, o.left = b[len(part):], o.left-int64(len(part))
		o.look(part)
	}
	return n, nil
}

// look goes through the next part of an object. Its last bytes are looked at
// again with the part after it, and what reaches the end counts only then: it
// may be longer.
func (o *objects) look(part []byte) {
	o.tail = append(o.tail, part...)
	o.secrets.find(o.tail, func(what string, from, to int) {
		if to < len(o.tail) || o.left == 0 {
			o.hit(o.tail[from:to], SecretError{Where: o.where, What: what})
		}
	})
	if over := len(o.tail) - 2*maxCredential; over > 0 {
		o.tail = append(o.tail[:0], o.tail[over:]...)
	}
}

// secretFree looks through everything a push of sha would add to GitHub: the
// files of every commit, also of those that later ones changed back, their
// names and the commits' texts. What the default branch holds already is no
// news: a repository's tests may have tokens of their own.
func (g *GitRepo) secretFree(ctx context.Context, sha string) error {
	main, err := g.mainHere(ctx)
	if err != nil {
		return err
	}
	list, err := g.git(ctx, opt{}, "rev-list", "--objects", sha, "--not", main)
	if err != nil || list == "" {
		return err
	}
	found := map[string]SecretError{}
	scan := &objects{secrets: g.cfg.Secrets, hit: func(value []byte, e SecretError) {
		if _, known := found[string(value)]; !known {
			found[string(value)] = e
		}
	}}
	if err := g.stream(ctx, opt{stdin: list}, scan, "cat-file", "--buffer", "--batch=%(objecttype) %(objectsize) %(rest)"); err != nil {
		return err
	}
	if len(found) == 0 {
		return nil
	}
	base, err := g.base(ctx, main, sha)
	if err != nil {
		return err
	}
	// The values go in over stdin: everybody on this machine can read a command
	// line.
	old, err := g.git(ctx, opt{stdin: strings.Join(slices.Collect(maps.Keys(found)), "\n") + "\n"},
		"grep", "-h", "-o", "-a", "-F", "-f", "-", main, base)
	if err != nil && gitexec.ExitCode(err) != 1 { // 1 is that there is none
		return fmt.Errorf("look for known credentials: %w", err)
	}
	for l := range strings.Lines(old) {
		delete(found, strings.TrimSpace(l))
	}
	if len(found) == 0 {
		return nil
	}
	e := found[slices.Min(slices.Collect(maps.Keys(found)))]
	return &e
}
