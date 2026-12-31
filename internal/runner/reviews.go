package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
)

// Reviews is implemented by a GitHub that can say what people want of a pull
// request. Only people count who may write to the repository: what they say
// reaches an agent, and anybody can write on a public pull request.
type Reviews interface {
	// Standing says how a pull request does, and whether somebody's last word
	// on it is that it must change.
	Standing(ctx context.Context, number int64) (Standing, error)
	// Comments returns what they wrote on it after since.
	Comments(ctx context.Context, number int64, since time.Time) (Heard, error)
}

// Heard is what people wrote on a pull request.
type Heard struct {
	Comments []run.Comment
	Others   int    // how many were left out because of who wrote them
	Blind    string // see Standing; those are left out as well, and not in Others
}

// Standing is a pull request as whoever may go on with it needs to know it.
type Standing struct {
	Open    bool
	HeadSHA string
	Branch  string // its head's; empty when that is in another repository
	// Author opened it, and Own is whether that is the runner itself.
	Author string
	Own    bool
	Body   string
	// Merged is whether it has merged, and MergeSHA the commit that made, when
	// the default branch has that now.
	Merged   bool
	MergeSHA string
	// By requested changes last, and nobody has taken that back. At is when.
	By string
	At time.Time
	// Blind is why GitHub does not tell the runner who may write to the
	// repository, if so. Then nobody counts.
	Blind string
}

// writersEvery is how old an answer may get about who may write.
const writersEvery = 5 * time.Minute

// writer is whether somebody may write to the repository.
type writer struct {
	yes   bool
	at    time.Time
	blind string // why GitHub refused to say
}

type person struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// personLogin is what GitHub allows. Nothing else gets into a request or a
// prompt.
var personLogin = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)

// writer says whether p is a person who may write to the repository. When
// GitHub does not say so, the answer is no.
func (g *GitHubREST) writer(ctx context.Context, p person) (writer, error) {
	if p.Type != "User" || !personLogin.MatchString(p.Login) {
		return writer{}, nil
	}
	us, err := g.whoami(ctx)
	if err != nil || p.Login == us {
		return writer{}, err
	}
	now := g.cfg.Now()
	g.mu.Lock()
	known, ok := g.writers[p.Login]
	g.mu.Unlock()
	if ok && now.Sub(known.at) < writersEvery {
		return known, nil
	}
	var got struct {
		Permission string `json:"permission"`
	}
	err = g.get(ctx, g.path+"/collaborators/"+url.PathEscape(p.Login)+"/permission", &got)
	if err != nil && !refused(err) {
		return writer{}, err
	}
	known = writer{yes: err == nil && (got.Permission == "admin" || got.Permission == "write"), at: now}
	if status(err) == http.StatusForbidden {
		known.blind = err.Error()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.writers[p.Login] = known
	return known, nil
}

type review struct {
	ID     int64     `json:"id"`
	State  string    `json:"state"`
	Body   string    `json:"body"`
	User   person    `json:"user"`
	At     time.Time `json:"submitted_at"`
	Commit string    `json:"commit_id"`
}

// reviews returns those of a pull request that were sent, oldest first.
func (g *GitHubREST) reviews(ctx context.Context, number int64) (all []review, err error) {
	err = pages(ctx, g, g.pullPath(number)+"/reviews?per_page=100", func(page []review) {
		for _, r := range page {
			if r.State != "PENDING" {
				all = append(all, r)
			}
		}
	})
	return all, err
}

// Standing says how a pull request does. See Reviews.
func (g *GitHubREST) Standing(ctx context.Context, number int64) (Standing, error) {
	var p struct {
		State    string `json:"state"`
		Merged   bool   `json:"merged"`
		MergeSHA string `json:"merge_commit_sha"`
		Body     string `json:"body"`
		User     person `json:"user"`
		Head     struct {
			SHA  string `json:"sha"`
			Ref  string `json:"ref"`
			Repo struct {
				ID int64 `json:"id"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Ref  string `json:"ref"`
			Repo struct {
				ID int64 `json:"id"`
			} `json:"repo"`
		} `json:"base"`
	}
	if err := g.get(ctx, g.pullPath(number), &p); err != nil {
		return Standing{}, err
	}
	us, err := g.whoami(ctx)
	if err != nil {
		return Standing{}, err
	}
	out := Standing{Open: p.State == "open", HeadSHA: p.Head.SHA, Author: p.User.Login, Own: us != "" && p.User.Login == us, Body: p.Body, Merged: p.Merged}
	if p.Head.Repo.ID != 0 && p.Head.Repo.ID == p.Base.Repo.ID {
		out.Branch = p.Head.Ref
	}
	if p.Merged {
		on, err := g.onDefaultBranch(ctx, p.Base.Ref, p.MergeSHA)
		if on {
			out.MergeSHA = p.MergeSHA
		}
		return out, err
	}
	if !out.Open {
		return out, nil
	}
	all, err := g.reviews(ctx, number)
	if err != nil {
		return Standing{}, err
	}
	last := map[person]review{}
	for _, r := range all {
		if r.State != "COMMENTED" {
			last[r.User] = r
		}
	}
	for who, r := range last {
		if r.State != "CHANGES_REQUESTED" || !r.At.After(out.At) {
			continue
		}
		w, err := g.writer(ctx, who)
		if err != nil {
			return Standing{}, err
		}
		if w.yes {
			out.By, out.At = who.Login, r.At
		}
		out.Blind = orElse(out.Blind, w.blind)
	}
	return out, nil
}

// onDefaultBranch reports whether a pull request into base merged as sha, and
// the default branch still has that commit.
func (g *GitHubREST) onDefaultBranch(ctx context.Context, base, sha string) (bool, error) {
	repo, err := g.facts(ctx)
	if err != nil || base != repo.DefaultBranch || sha == "" {
		return false, err
	}
	head, err := g.DefaultBranchHead(ctx)
	if err != nil {
		return false, err
	}
	var cmp struct {
		BehindBy *int `json:"behind_by"`
	}
	// The second page leaves out the files, which nobody here reads.
	err = g.get(ctx, g.path+"/compare/"+url.PathEscape(sha)+"..."+head+"?per_page=1&page=2", &cmp)
	if status(err) == http.StatusNotFound {
		return false, nil // the commit is gone
	}
	return err == nil && cmp.BehindBy != nil && *cmp.BehindBy == 0, err
}

// Comments returns what people wrote on a pull request. See Reviews.
func (g *GitHubREST) Comments(ctx context.Context, number int64, since time.Time) (out Heard, err error) {
	defer func() {
		if errors.Is(err, errTooMuch) {
			err = &RefusedError{What: fmt.Sprintf("#%d has more comments than this runner reads", number), Err: err}
		}
	}()
	if since.IsZero() {
		return Heard{}, errors.New("nobody knows which comments are answered already")
	}
	add := func(who person, at time.Time, where, text string) error {
		if text == "" || !at.After(since) {
			return nil
		}
		w, err := g.writer(ctx, who)
		switch {
		case err != nil:
			return err
		case w.yes:
			out.Comments = append(out.Comments, run.Comment{By: who.Login, At: at, Where: where, Text: text})
		case w.blind != "":
			out.Blind = w.blind
		case who.Type == "User":
			out.Others++
		}
		return nil
	}
	reviews, err := g.reviews(ctx, number)
	if err != nil {
		return Heard{}, err
	}
	byID := map[int64]review{}
	for _, r := range reviews {
		byID[r.ID] = r
		if r.State == "DISMISSED" {
			continue // somebody has taken it back
		}
		if err := add(r.User, r.At, "", r.Body); err != nil {
			return Heard{}, err
		}
	}

	type lineComment struct {
		Review int64     `json:"pull_request_review_id"`
		Path   string    `json:"path"`
		Line   int       `json:"line"`
		Was    int       `json:"original_line"`
		Commit string    `json:"original_commit_id"`
		Side   string    `json:"side"`
		Body   string    `json:"body"`
		User   person    `json:"user"`
		At     time.Time `json:"created_at"`
	}
	var lines []lineComment
	if err := pages(ctx, g, g.pullPath(number)+"/comments?per_page=100", func(page []lineComment) { lines = append(lines, page...) }); err != nil {
		return Heard{}, err
	}
	for _, c := range lines {
		// Nobody saw it before its review was sent, however long ago it was
		// written.
		if of, ok := byID[c.Review]; ok {
			c.At = latest(c.At, of.At)
			if of.State == "DISMISSED" {
				continue
			}
		}
		where := strconv.Quote(c.Path)
		switch {
		case c.Line != 0 && c.Side == "LEFT":
			where += fmt.Sprintf(", line %d before the change", c.Line)
		case c.Line != 0:
			where += fmt.Sprintf(", line %d", c.Line)
		case c.Was != 0:
			where += fmt.Sprintf(", line %d of commit %s, which has changed since", c.Was, short(c.Commit))
		}
		if err := add(c.User, c.At, where, c.Body); err != nil {
			return Heard{}, err
		}
	}

	type talk struct {
		Body string    `json:"body"`
		User person    `json:"user"`
		At   time.Time `json:"created_at"`
	}
	var talks []talk
	// GitHub's since goes by the last change, so it leaves out none that is new.
	after := url.QueryEscape(since.UTC().Format(time.RFC3339))
	if err := pages(ctx, g, fmt.Sprintf("%s/issues/%d/comments?since=%s&per_page=100", g.path, number, after), func(page []talk) { talks = append(talks, page...) }); err != nil {
		return Heard{}, err
	}
	for _, c := range talks {
		if err := add(c.User, c.At, "", c.Body); err != nil {
			return Heard{}, err
		}
	}
	return out, nil
}
