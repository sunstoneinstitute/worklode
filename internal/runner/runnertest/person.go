package runnertest

import (
	"slices"
	"time"
)

// Who ordered a merge, beside the name that Hub.Arm was given.
const (
	TheRun   = "the run"
	Somebody = "somebody"
	// Opener is who has opened what the run did not.
	Opener = "carol"
)

// Landing is one merge, as GitHub did it.
type Landing struct {
	Number  int64
	Branch  string
	Base    string // the branch it went into; empty for the default branch
	HeadSHA string
	By      string // who ordered it
	At      time.Time
}

// Shown is what the page of a pull request shows a person.
type Shown struct {
	Number               int64
	Branch, Base         string
	HeadSHA              string
	Open, Merged, Queued bool
	Draft, ReviewOpen    bool
	Title, OpenedBy      string // by whom, if not by the run
	Order                string // who has ordered its merge, if anybody has
}

// Look returns what GitHub shows of every pull request now, and all merges.
func (h *Hub) Look() (prs []Shown, landings []Landing) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.play()
	for _, p := range h.prs {
		s := Shown{Number: p.Number, Branch: p.branch, Base: p.OtherBase, HeadSHA: p.HeadSHA, Open: p.Open, Merged: p.Merged, Queued: p.Queued, Draft: p.Draft, ReviewOpen: p.ReviewOpen, Title: p.title, OpenedBy: p.OpenedBy}
		if s.Order = p.order; p.Queued {
			s.Order = p.by
		}
		prs = append(prs, s)
	}
	return prs, slices.Clone(h.landings)
}

// Close is a person closing a pull request.
func (h *Hub) Close(number int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.play()
	p := h.prs[number-1]
	p.Open, p.UpdatedAt, p.order = false, h.Clock.Now(), ""
	if p.Queued {
		p.Queued, p.Dequeued = false, true
	}
}

// Reopen is a person opening a pull request again. GitHub does not let them
// when it has merged, when its branch is gone, or when the branch has another.
func (h *Hub) Reopen(number int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.play()
	p := h.prs[number-1]
	if p.Open || p.Merged || h.Origin.Head(p.branch) == "" || slices.ContainsFunc(h.prs, func(o *pull) bool { return o.Open && o.branch == p.branch }) {
		return false
	}
	p.Open, p.UpdatedAt = true, h.Clock.Now()
	return true
}

// Retarget is a person changing the branch that a pull request goes into; empty
// is the default branch. The merge queue is only for that one.
func (h *Hub) Retarget(number int64, base string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.play()
	p := h.prs[number-1]
	if p.OtherBase, p.UpdatedAt = base, h.Clock.Now(); p.Queued {
		p.Queued, p.Dequeued = false, true
	}
}

// At is for Origin: what a commit holds on top of the default branch, whatever has
// become of its branch.
func (r *Remote) At(sha string) map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.known[sha].files()
}

// Branch returns what a branch holds on top of the default branch, and whether
// there is one of that name.
func (r *Remote) Branch(name string) (files map[string]string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w, ok := r.branches[name]
	return w.files(), ok
}

// Copies returns the names under which work of a branch is kept, oldest first.
func (r *Remote) Copies(branch string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.copies(branch)
}
