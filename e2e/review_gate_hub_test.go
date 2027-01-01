//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// gateHub is a GitHub for the review gate: it holds pull requests, commit statuses
// and a merge queue, sends the deliveries GitHub sends, and merges by GitHub's
// rules. Every main branch requires the statuses ci and worklode/review, and that of
// repoLoose ci alone.
type gateHub struct {
	mu      sync.Mutex
	prs     []*hubPR
	entries []*hubEntry
	tip     map[string]string   // repo to the commit its main is at
	posted  map[string][]string // repo@sha to every "state: description" of worklode/review
	calls   []string            // every request to merge, enqueue or arm: "op repo#number@head"
	clock   time.Time
	// out are the deliveries to send, in order.
	out chan hubDelivery
}

type hubDelivery struct {
	event   string
	payload map[string]any
	sent    chan struct{} // closed once Worklode answered
}

type hubPR struct {
	repo           string
	number         int
	ref, sha, base string
	draft          bool
	ci             bool // the check ci has passed
	conflicts      bool
	armed          bool
	merged, closed bool
	files          []string
	updated        time.Time
	reviews        []map[string]any // what people said of it here, oldest first
}

func (p *hubPR) name() string { return fmt.Sprintf("%s#%d", p.repo, p.number) }

type hubEntry struct {
	pr        *hubPR
	sha, base string
}

const (
	repoOne   = "gate/one"
	repoTwo   = "gate/two"
	repoQueue = "gate/queue"
	repoAdv   = "gate/advisory"
	repoOff   = "gate/off"
	repoNight = "gate/night"
	repoLoose = "gate/loose"
)

func newGateHub() *gateHub {
	return &gateHub{tip: map[string]string{}, posted: map[string][]string{},
		clock: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), out: make(chan hubDelivery, 1000)}
}

// sha40 makes a commit id from a name.
func sha40(name string) string { return fmt.Sprintf("%x%040d", name, 0)[:40] }

func (h *gateHub) main(repo string) string {
	if h.tip[repo] == "" {
		h.tip[repo] = sha40("main of " + repo[5:])
	}
	return h.tip[repo]
}

func (h *gateHub) state(p *hubPR) string {
	last := ""
	if s := h.posted[p.repo+"@"+p.sha]; len(s) > 0 {
		last, _, _ = strings.Cut(s[len(s)-1], ":")
	}
	switch {
	case p.draft:
		return "draft"
	case p.conflicts:
		return "dirty"
	case p.ci && (last == "success" || p.repo == repoLoose):
		return "clean"
	}
	return "blocked"
}

func (h *gateHub) object(p *hubPR) map[string]any {
	state := "open"
	if p.closed || p.merged {
		state = "closed"
	}
	out := map[string]any{
		"number": p.number, "title": "Change " + p.name(), "state": state, "merged": p.merged, "draft": p.draft,
		"html_url": "https://github.com/" + p.repo + "/pull/" + strconv.Itoa(p.number), "body": "",
		"created_at": "2026-12-01T09:00:00Z", "updated_at": p.updated, "node_id": p.name(),
		"head": map[string]any{"ref": p.ref, "sha": p.sha},
		"base": map[string]any{"ref": p.base, "repo": map[string]any{"default_branch": "main"}},
		"user": map[string]any{"login": "someone"}, "changed_files": len(p.files), "mergeable_state": h.state(p),
	}
	if p.merged {
		out["merge_commit_sha"], out["merged_at"] = sha40("merge "+p.sha[:16]), p.updated
	}
	if p.armed {
		out["auto_merge"] = map[string]any{"merge_method": "squash"}
	}
	return out
}

func (h *gateHub) find(name string) *hubPR {
	for _, p := range h.prs {
		if p.name() == name {
			return p
		}
	}
	return nil
}

// send queues a delivery. The caller holds the lock.
func (h *gateHub) send(event, repo string, payload map[string]any) chan struct{} {
	payload["repository"] = map[string]any{"full_name": repo, "default_branch": "main"}
	d := hubDelivery{event: event, payload: payload, sent: make(chan struct{})}
	h.out <- d
	return d.sent
}

func (h *gateHub) sendPR(action string, p *hubPR) chan struct{} {
	return h.send("pull_request", p.repo, map[string]any{"action": action, "pull_request": h.object(p)})
}

// touch moves the pull request's clock on, as every change to it does.
func (h *gateHub) touch(p *hubPR) {
	h.clock = h.clock.Add(time.Second)
	p.updated = h.clock
}

// change applies f to p and delivers action, or loses the delivery when action is
// empty.
func (h *gateHub) change(p *hubPR, action string, f func()) {
	h.mu.Lock()
	f()
	h.touch(p)
	if action == "synchronize" { // a push leaves the queue, and auto-merge stays on
		h.dequeue(p, "UNKNOWN_REMOVAL_REASON")
	}
	h.settle()
	var sent chan struct{}
	if action != "" {
		sent = h.sendPR(action, p)
	}
	h.mu.Unlock()
	if sent != nil {
		<-sent
	}
}

func (h *gateHub) open(p *hubPR, lost bool) *hubPR {
	action := "opened"
	if lost {
		action = ""
	}
	if p.base == "" {
		p.base = "main"
	}
	if len(p.files) == 0 {
		p.files = []string{"README.md"}
	}
	h.change(p, action, func() {
		p.number = len(h.prs) + 1
		h.prs = append(h.prs, p)
	})
	return p
}

func (h *gateHub) push(p *hubPR, sha string) {
	h.change(p, "synchronize", func() { p.sha = sha })
}

// merge puts p on main. The caller holds the lock.
func (h *gateHub) merge(p *hubPR, tip string) {
	p.merged, p.armed = true, false
	h.touch(p)
	h.tip[p.repo] = tip
	h.sendPR("closed", p)
	h.send("push", p.repo, map[string]any{"ref": "refs/heads/main", "after": tip,
		"commits": []map[string]any{{"id": tip, "message": "Land " + p.name()}}})
}

// enqueue adds a merge queue entry for p on top of what is there. The caller holds
// the lock.
func (h *gateHub) enqueue(p *hubPR) *hubEntry {
	base := h.main(p.repo)
	for _, e := range h.entries {
		if e.pr.repo == p.repo {
			base = e.sha
		}
	}
	e := &hubEntry{pr: p, sha: sha40("q " + p.name()[5:] + p.sha[:12]), base: base}
	h.entries = append(h.entries, e)
	h.sendEntry("checks_requested", e)
	return e
}

func (h *gateHub) sendEntry(action string, e *hubEntry) chan struct{} {
	return h.send("merge_group", e.pr.repo, map[string]any{"action": action, "merge_group": map[string]any{
		"head_sha": e.sha, "base_sha": e.base, "base_ref": "refs/heads/main", "head_ref": e.ref()}})
}

func (e *hubEntry) ref() string {
	return fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", e.pr.number, e.base)
}

// dequeue takes p out of the merge queue and says why, or reports that it is not in
// it. The caller holds the lock.
func (h *gateHub) dequeue(p *hubPR, reason string) bool {
	n := len(h.entries)
	h.entries = slices.DeleteFunc(h.entries, func(e *hubEntry) bool {
		if e.pr == p {
			h.sendEntry("destroyed", e)
		}
		return e.pr == p
	})
	if len(h.entries) == n {
		return false
	}
	h.send("pull_request", p.repo, map[string]any{"action": "dequeued", "reason": reason, "pull_request": h.object(p)})
	return true
}

// settle does what GitHub does by itself: it merges armed pull requests and queue
// entries that have everything they need. The caller holds the lock.
func (h *gateHub) settle() {
	for _, p := range h.prs {
		if p.armed && !p.merged && h.state(p) == "clean" {
			if p.repo == repoQueue {
				p.armed = false
				h.enqueue(p)
			} else {
				h.merge(p, sha40("merge "+p.sha[:16]))
			}
		}
	}
	for i := 0; i < len(h.entries); i++ {
		e := h.entries[i]
		s := h.posted[e.pr.repo+"@"+e.sha]
		if e.base == h.main(e.pr.repo) && len(s) > 0 && strings.HasPrefix(s[len(s)-1], "success") {
			h.entries = slices.Delete(h.entries, i, i+1)
			h.merge(e.pr, e.sha)
			h.sendEntry("destroyed", e)
			i = -1
		}
	}
}

// reviewed is a review by login on p. Its delivery is lost unless told is true.
func (h *gateHub) reviewed(p *hubPR, login, state string, told bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.touch(p)
	r := map[string]any{"user": map[string]any{"login": login, "type": "User"}, "state": state, "submitted_at": p.updated}
	p.reviews = append(p.reviews, r)
	if told {
		h.send("pull_request_review", p.repo, map[string]any{"action": "submitted", "review": r, "pull_request": h.object(p)})
	}
}

func (h *gateHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	reply := func(code int, v any) {
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	body, _ := io.ReadAll(r.Body)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.URL.Path == "/app/installations/7/access_tokens":
		reply(200, map[string]any{"token": "ghs_test"})
		return
	case r.URL.Path == "/graphql":
		h.graphQL(body, reply)
		return
	case len(parts) < 3 || parts[0] != "repos":
		reply(404, map[string]any{"message": "Not Found"})
		return
	}
	repo, rest := parts[1]+"/"+parts[2], parts[3:]
	list := func(keep func(*hubPR) bool) {
		out := []map[string]any{}
		for _, p := range h.prs {
			if p.repo == repo && !p.closed && !p.merged && keep(p) {
				out = append(out, h.object(p))
			}
		}
		reply(200, out)
	}
	at := func(i int) string {
		if i < len(rest) {
			return rest[i]
		}
		return ""
	}
	pr := h.find(repo + "#" + at(1))
	switch {
	case len(rest) == 0:
		reply(200, map[string]any{"default_branch": "main", "allow_squash_merge": true})
	case at(0) == "installation":
		reply(200, map[string]any{"id": 7})
	case at(0) == "rules":
		rules := []map[string]any{}
		if at(2) == "main" {
			checks := []map[string]any{{"context": "ci"}}
			if repo != repoLoose {
				checks = append(checks, map[string]any{"context": "worklode/review"})
			}
			rules = append(rules, map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": checks}})
			if repo == repoQueue {
				rules = append(rules, map[string]any{"type": "merge_queue"})
			}
		}
		reply(200, rules)
	case at(0) == "pulls" && len(rest) == 1:
		list(func(*hubPR) bool { return true })
	case at(0) == "commits" && at(2) == "pulls":
		list(func(p *hubPR) bool { return p.sha == at(1) })
	case at(0) == "git" && at(1) == "matching-refs":
		refs := []map[string]any{}
		for _, e := range h.entries {
			if e.pr.repo == repo {
				refs = append(refs, map[string]any{"ref": e.ref(), "object": map[string]any{"sha": e.sha}})
			}
		}
		reply(200, refs)
	case at(0) == "compare":
		on, _, _ := strings.Cut(at(1), "...")
		if on == h.main(repo) {
			reply(200, map[string]any{"status": "identical"})
		} else {
			reply(200, map[string]any{"status": "diverged"})
		}
	case at(0) == "statuses" && r.Method == http.MethodPost:
		var st struct{ State, Context, Description string }
		json.Unmarshal(body, &st)
		if st.Context == "worklode/review" {
			k := repo + "@" + at(1)
			h.posted[k] = append(h.posted[k], st.State+": "+st.Description)
			h.settle()
		}
		reply(201, map[string]any{})
	case at(0) == "pulls" && pr != nil && len(rest) == 2:
		reply(200, h.object(pr))
	case at(0) == "pulls" && pr != nil && at(2) == "files":
		files := []map[string]any{}
		for _, f := range pr.files {
			files = append(files, map[string]any{"filename": f, "status": "modified"})
		}
		reply(200, files)
	case at(0) == "pulls" && pr != nil && at(2) == "reviews":
		reply(200, append([]map[string]any{}, pr.reviews...))
	case at(0) == "collaborators" && at(2) == "permission":
		reply(200, map[string]any{"permission": "write"})
	case at(0) == "pulls" && pr != nil && at(2) == "merge":
		var in struct{ SHA string }
		json.Unmarshal(body, &in)
		h.calls = append(h.calls, "merge "+pr.name()+"@"+in.SHA)
		switch {
		case in.SHA != pr.sha:
			reply(409, map[string]any{"message": "Head branch was modified. Review and try the merge again."})
		case h.state(pr) != "clean" || repo == repoQueue:
			reply(405, map[string]any{"message": "Pull Request is not mergeable"})
		default:
			h.merge(pr, sha40("merge "+pr.sha[:16]))
			reply(200, map[string]any{"merged": true})
		}
	default:
		reply(404, map[string]any{"message": "Not Found"})
	}
}

func (h *gateHub) graphQL(body []byte, reply func(int, any)) {
	var in struct {
		Query     string
		Variables struct{ ID, Head string }
	}
	json.Unmarshal(body, &in)
	pr := h.find(in.Variables.ID)
	refuse := func(why string) { reply(200, map[string]any{"errors": []map[string]any{{"message": why}}}) }
	if pr == nil {
		refuse("Could not resolve to a node")
		return
	}
	is := func(op string) bool { return strings.Contains(in.Query, "{"+op+"(") }
	call := func(op string) { h.calls = append(h.calls, op+" "+pr.name()+"@"+in.Variables.Head) }
	switch {
	case is("enqueuePullRequest"):
		call("enqueue")
		if in.Variables.Head != pr.sha || h.state(pr) != "clean" {
			refuse("Pull request is not mergeable")
			return
		}
		h.enqueue(pr)
		h.sendPR("enqueued", pr)
	case is("enablePullRequestAutoMerge"):
		call("auto_merge")
		if in.Variables.Head != pr.sha || h.state(pr) != "blocked" {
			refuse("Pull request is in clean status")
			return
		}
		pr.armed = true
		h.sendPR("auto_merge_enabled", pr)
	case is("disablePullRequestAutoMerge"):
		pr.armed = false
		h.sendPR("auto_merge_disabled", pr)
	case strings.Contains(in.Query, "isInMergeQueue"):
		queued := slices.ContainsFunc(h.entries, func(e *hubEntry) bool { return e.pr == pr })
		reply(200, map[string]any{"data": map[string]any{"node": map[string]any{"isInMergeQueue": queued}}})
		return
	case is("dequeuePullRequest"):
		if !h.dequeue(pr, "MANUAL") {
			refuse("Pull request is not in the merge queue")
			return
		}
	}
	reply(200, map[string]any{"data": map[string]any{}})
}

// last returns the last review status on a commit, and history all of them.
func (h *gateHub) last(repo, sha string) string {
	if all := h.history(repo, sha); len(all) > 0 {
		return all[len(all)-1]
	}
	return ""
}

func (h *gateHub) history(repo, sha string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.posted[repo+"@"+sha])
}

// waitFor blocks until ok is true.
func waitFor(t *testing.T, what string, ok func() bool, got func() any) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen; have %v", what, got())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// want blocks until the last review status on a commit starts with want.
func (h *gateHub) want(t *testing.T, repo, sha, want string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("status %q", want), func() bool { return strings.HasPrefix(h.last(repo, sha), want) },
		func() any { return h.history(repo, sha) })
}

// is reports whether f holds for p now.
func (h *gateHub) is(f func() bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return f()
}

func (h *gateHub) wantMerged(t *testing.T, p *hubPR) {
	t.Helper()
	waitFor(t, "merge of "+p.name(), func() bool { return h.is(func() bool { return p.merged }) },
		func() any { return h.landings(p) })
}

func (h *gateHub) landings(p *hubPR) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, c := range h.calls {
		if strings.Contains(c, " "+p.name()+"@") {
			out = append(out, c)
		}
	}
	return out
}
