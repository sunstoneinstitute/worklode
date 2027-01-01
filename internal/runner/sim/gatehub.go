package sim

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// The world's GitHub as the server's own client sees it: the REST and GraphQL calls
// of internal/githubauth, over a scheme of its own that never leaves the process.
// An endpoint that nobody has written down here breaks the night, so that no answer
// is made up by accident.

// reviewStatus is the status that the server posts for the gate.
const reviewStatus = "worklode/review"

// queueLimit is how long an entry of the merge queue waits for a required status.
const queueLimit = time.Hour

// githubs are the nights that are being played, by the host in their URLs. A
// transport is the program's, so all nights share it.
var (
	githubs    sync.Map
	plugGitHub sync.Once
)

func throughSim(req *http.Request) (*http.Response, error) {
	g, ok := githubs.Load(req.URL.Host)
	if !ok {
		return nil, fmt.Errorf("no night has a GitHub at %s", req.URL.Host)
	}
	return g.(*gateNight).RoundTrip(req)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// appKey signs what the server says to GitHub, which nobody checks here.
var appKey = sync.OnceValue(func() string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
})

func (g *gateNight) host() string { return strings.TrimPrefix(fmt.Sprintf("%p", g), "0x") }

// configure gives the server its GitHub App, and takes the passes of its loops.
func (g *gateNight) configure(cfg *api.Config) {
	plugGitHub.Do(func() { http.DefaultTransport.(*http.Transport).RegisterProtocol("sim", roundTrip(throughSim)) })
	githubs.Store(g.host(), g)
	cfg.GitHubAppID, cfg.GitHubAppPrivateKey = "1", appKey()
	cfg.GitHubAPIForTest, cfg.LoopsForTest = "sim://"+g.host(), &g.loops
}

func (g *gateNight) close() {
	if g != nil {
		githubs.Delete(g.host())
	}
}

// RoundTrip answers one call of the server.
func (g *gateNight) RoundTrip(req *http.Request) (*http.Response, error) {
	if g.down {
		if g.passing {
			panic(serverDied{})
		}
		return nil, errNetwork
	}
	if g.w.netLoss["github"].After(g.w.now) {
		return nil, errNetwork
	}
	var sent []byte
	if req.Body != nil {
		var err error
		if sent, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		req.Body.Close()
	}
	code, out, err := g.answer(req.Method, req.URL, sent)
	if err != nil {
		return nil, err
	}
	if g.down { // it died on what this call did
		panic(serverDied{})
	}
	body := jsonOf(out)
	return &http.Response{
		StatusCode: code, Status: fmt.Sprintf("%d %s", code, http.StatusText(code)), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req,
	}, nil
}

type object = map[string]any

func message(text string) object { return object{"message": text} }

var (
	onePull   = regexp.MustCompile(`^/pulls/(\d+)$`)
	pullFiles = regexp.MustCompile(`^/pulls/(\d+)/files$`)
	reviewsOf = regexp.MustCompile(`^/pulls/(\d+)/reviews$`)
	mayDo     = regexp.MustCompile(`^/collaborators/([^/]+)/permission$`)
	pullsAt   = regexp.MustCompile(`^/commits/([0-9a-f]+)/pulls$`)
	statusOf  = regexp.MustCompile(`^/statuses/([0-9a-f]+)$`)
	compared  = regexp.MustCompile(`^/compare/([0-9a-f]+)\.\.\.(.+)$`)
)

func (g *gateNight) answer(method string, u *url.URL, sent []byte) (int, any, error) {
	h := g.w.hub
	switch {
	case u.Path == "/graphql":
		return g.graphQL(sent)
	case strings.HasPrefix(u.Path, "/app/installations/"):
		return http.StatusCreated, object{"token": "simulated"}, nil
	}
	path, ok := strings.CutPrefix(u.Path, "/repos/"+repoName)
	if !ok { // the repository of another project has no App
		return http.StatusNotFound, message("Not Found"), nil
	}
	pull := func(number string) *PullRequest {
		n, _ := strconv.ParseInt(number, 10, 64)
		return h.byNumber(n)
	}
	if method == http.MethodPost {
		m := statusOf.FindStringSubmatch(path)
		if m == nil {
			return 0, nil, g.unknown(method, u)
		}
		var st githubauth.CommitStatus
		if err := json.Unmarshal(sent, &st); err != nil {
			return 0, nil, err
		}
		return g.takeStatus(m[1], st)
	}
	if method != http.MethodGet {
		return 0, nil, g.unknown(method, u)
	}
	switch path {
	case "/installation":
		return http.StatusOK, object{"id": 7, "permissions": object{}}, nil
	case "":
		return http.StatusOK, object{"default_branch": mainBranch, "allow_squash_merge": true}, nil
	case "/environments":
		return http.StatusOK, object{"environments": []any{}}, nil
	case "/releases/latest":
		return http.StatusNotFound, message("Not Found"), nil
	case "/rules/branches/" + mainBranch:
		return http.StatusOK, g.rules(), nil
	case "/pulls":
		if u.Query().Get("page") != "1" || u.Query().Get("state") != "open" {
			return http.StatusOK, []any{}, nil
		}
		open := []any{}
		for _, pr := range h.prs {
			if pr.state == "open" {
				open = append(open, g.pull(pr, false))
			}
		}
		return http.StatusOK, open, nil
	case "/git/matching-refs/heads/gh-readonly-queue/":
		refs := []any{}
		for _, pr := range h.queue {
			if s := pr.inQueue; s != nil && !s.dropped {
				refs = append(refs, object{"ref": "refs/heads/" + h.queueRef(s), "object": object{"sha": s.sha}})
			}
		}
		return http.StatusOK, refs, nil
	}
	if m := onePull.FindStringSubmatch(path); m != nil {
		if pr := pull(m[1]); pr != nil {
			return http.StatusOK, g.pull(pr, true), nil
		}
		return http.StatusNotFound, message("Not Found"), nil
	}
	if m := pullFiles.FindStringSubmatch(path); m != nil {
		files := []any{}
		if pr := pull(m[1]); pr != nil && u.Query().Get("page") == "1" {
			for _, f := range h.filesOf(pr) {
				files = append(files, object{"filename": f, "status": "modified"})
			}
		}
		return http.StatusOK, files, nil
	}
	if m := reviewsOf.FindStringSubmatch(path); m != nil {
		all := []any{}
		if pr := pull(m[1]); pr != nil && u.Query().Get("page") == "1" && g.mutant != NoReviews {
			for _, s := range pr.reviews() {
				r := h.reviewObject(s)
				r["state"] = s.state // in capitals, other than in a delivery
				all = append(all, r)
			}
		}
		return http.StatusOK, all, nil
	}
	if m := mayDo.FindStringSubmatch(path); m != nil {
		switch {
		case mayWrite[m[1]]:
			return http.StatusOK, object{"permission": "write"}, nil
		case m[1] == aReader:
			return http.StatusOK, object{"permission": "read"}, nil
		}
		return http.StatusNotFound, message("Not Found"), nil
	}
	if m := pullsAt.FindStringSubmatch(path); m != nil {
		at := []any{}
		for _, pr := range h.prs {
			if pr.head == m[1] {
				at = append(at, g.pull(pr, false))
			}
		}
		return http.StatusOK, at, nil
	}
	if m := compared.FindStringSubmatch(path); m != nil && m[2] == mainBranch {
		status := "diverged"
		if h.isOnMain(m[1]) {
			status = "ahead"
		}
		return http.StatusOK, object{"status": status}, nil
	}
	if name, ok := strings.CutPrefix(path, "/contents/"); ok {
		sha, err := h.git(h.bare, "github", "rev-parse", "--verify", "-q", u.Query().Get("ref")+":"+name)
		if err != nil {
			return http.StatusNotFound, message("Not Found"), nil //nolint:nilerr // there is no such file
		}
		return http.StatusOK, object{"type": "file", "sha": sha}, nil
	}
	return 0, nil, g.unknown(method, u)
}

func (g *gateNight) unknown(method string, u *url.URL) error {
	panic(fmt.Sprintf("simulator: the server asks GitHub for %s %s, which is not played", method, u))
}

func (g *gateNight) rules() []any {
	required := []any{}
	for _, j := range g.w.sc.CI.Jobs {
		required = append(required, object{"context": j})
	}
	if g.Required {
		required = append(required, object{"context": reviewStatus})
	}
	return []any{
		object{"type": "merge_queue"}, object{"type": "pull_request"},
		object{"type": "required_status_checks", "parameters": object{"required_status_checks": required}},
	}
}

// pull is a pull request as the REST API has it. Only a read of one says whether it
// can merge, and GitHub works that out after the first who asks.
func (g *gateNight) pull(pr *PullRequest, one bool) object {
	out := g.w.hub.pullObject(pr)
	out["node_id"], out["auto_merge"] = fmt.Sprintf("PR_%d", pr.number), nil
	if pr.armed && pr.state == "open" {
		out["auto_merge"] = object{"merge_method": "squash"}
	}
	if one {
		out["changed_files"], out["mergeable_state"] = len(g.w.hub.filesOf(pr)), g.mergeable(pr)
	}
	return out
}

func (g *gateNight) mergeable(pr *PullRequest) string {
	h := g.w.hub
	if pr.state != "open" {
		return "unknown"
	}
	if key := h.heads[mainBranch] + pr.head; g.computed[pr.number] != key {
		if g.computed[pr.number] = key; g.rng.IntN(3) == 0 {
			return "unknown"
		}
	}
	switch {
	case h.conflicts(pr.head):
		return "dirty"
	case pr.draft:
		return "draft"
	case !pr.green() || g.holds(pr.head) != "":
		return "blocked"
	}
	return "clean"
}

// filesOf is every file that a pull request changes.
func (h *Hub) filesOf(pr *PullRequest) []string {
	base, err := h.git(h.bare, "github", "merge-base", mainBranch, pr.head)
	if err != nil {
		return nil
	}
	out := h.must(h.bare, "github", "diff", "--name-only", "--no-renames", "-z", base, pr.head)
	return slices.DeleteFunc(strings.Split(out, "\x00"), func(f string) bool { return f == "" })
}

// takeStatus is a status that the server posts.
func (g *gateNight) takeStatus(sha string, st githubauth.CommitStatus) (int, any, error) {
	w := g.w
	if w.now.Before(g.refuses) {
		w.logf("GitHub refuses a status")
		return http.StatusBadGateway, message("Server Error"), nil
	}
	if g.statuses[sha] == nil {
		g.statuses[sha] = map[string]string{}
	}
	g.statuses[sha][st.Context] = st.State
	g.posted++
	w.logf("%s on %.8s: %s (%s)", st.Context, sha, st.State, st.Description)
	if st.Context == reviewStatus {
		g.judgeStatus(sha, st)
		w.hub.statusPosted(sha)
	}
	if st.Context == reviewStatus && g.forgets > 0 {
		g.forgets--
		w.logf("the answer to a status is lost")
		return 0, nil, errNoReply
	}
	return http.StatusCreated, object{}, nil
}

// statusOn is what a commit's status says: success, failure, pending, or "" while
// there is none.
func (g *gateNight) statusOn(sha, context string) string {
	if g == nil {
		return ""
	}
	if s := g.statuses[sha][context]; s != "error" {
		return s
	}
	return "failure"
}

// holds is why a commit cannot go into the merge queue for the sake of the status,
// or "".
func (g *gateNight) holds(sha string) string {
	if g == nil || !g.Required || g.statusOn(sha, reviewStatus) == "success" {
		return ""
	}
	return fmt.Sprintf("Required status check %q is expected.", reviewStatus)
}

// statusPosted goes on with whatever has waited for a status on that commit.
func (h *Hub) statusPosted(sha string) {
	for _, pr := range slices.Clone(h.queue) {
		if s := pr.inQueue; s != nil && s.sha == sha && !s.dropped && s.ended() {
			h.conclude(s)
		}
	}
	for _, pr := range h.prs {
		if pr.state == "open" && pr.head == sha && pr.armed && pr.green() && !slices.Contains(h.queue, pr) {
			h.enqueue(pr) //nolint:errcheck // it waits on, or GitHub says on the page why not
		}
	}
}

// entryWaits is whether an entry of the merge queue whose checks have passed cannot
// merge for the sake of the status. One that failed is thrown out.
func (h *Hub) entryWaits(pr *PullRequest, s *suite) bool {
	g := h.w.gate
	if g == nil || !g.Required {
		return false
	}
	switch g.statusOn(s.sha, reviewStatus) {
	case "success":
		return false
	case "failure":
		h.leaveQueue(pr, "a required status failed on its entry")
		return true
	}
	h.w.logf("the queue's entry for pull request %d waits for %s", pr.number, reviewStatus)
	h.w.after(queueLimit, func() {
		if pr.inQueue == s && !s.dropped && slices.Contains(h.queue, pr) {
			h.leaveQueue(pr, "a required status did not come")
		}
	})
	return true
}

// graphQL is the few mutations of the server, and its question about the queue.
func (g *gateNight) graphQL(sent []byte) (int, any, error) {
	h, w := g.w.hub, g.w
	var in struct {
		Query     string `json:"query"`
		Variables struct {
			ID   string `json:"id"`
			Head string `json:"head"`
		} `json:"variables"`
	}
	if err := json.Unmarshal(sent, &in); err != nil {
		return 0, nil, err
	}
	number, _ := strconv.ParseInt(strings.TrimPrefix(in.Variables.ID, "PR_"), 10, 64)
	pr := h.byNumber(number)
	refuse := func(format string, args ...any) (int, any, error) {
		w.logf("GitHub refuses the server on pull request %d: %s", number, fmt.Sprintf(format, args...))
		return http.StatusOK, object{"data": nil, "errors": []any{message(fmt.Sprintf(format, args...))}}, nil
	}
	done := object{"data": object{}}
	if pr == nil {
		return refuse("Could not resolve to a node with the global id of '%s'", in.Variables.ID)
	}
	queued := slices.Contains(h.queue, pr)
	ordered := func(how string, do func() error) (int, any, error) {
		if g.dies == diesBefore {
			g.die(g.diesFor)
			return http.StatusOK, done, nil // which nobody reads
		}
		g.judgeOrder(pr, how)
		by := pr.orderedBy
		pr.orderedBy = theGate
		w.logf("the server orders: %s pull request %d", how, pr.number)
		if err := do(); err != nil {
			pr.orderedBy = by
			return refuse("%v", err)
		}
		if g.dies == diesAfter {
			g.die(g.diesFor)
		}
		return http.StatusOK, done, nil
	}
	switch {
	case strings.Contains(in.Query, "isInMergeQueue"):
		return http.StatusOK, object{"data": object{"node": object{"isInMergeQueue": queued}}}, nil
	case strings.Contains(in.Query, "enqueuePullRequest"):
		switch {
		case queued:
			return refuse("Pull request is already in the queue")
		case pr.state == "open" && in.Variables.Head != pr.head:
			return refuse("Head branch was modified. Review and try the merge again.")
		}
		return ordered("queue", func() error { return h.enqueue(pr) })
	case strings.Contains(in.Query, "enablePullRequestAutoMerge"):
		switch {
		case pr.state != "open" || pr.draft:
			return refuse("Pull request is in draft or closed")
		case in.Variables.Head != pr.head:
			return refuse("Head branch was modified. Review and try the merge again.")
		case pr.armed || queued:
			return refuse("Auto merge is already enabled")
		case pr.green() && g.holds(pr.head) == "" && !h.conflicts(pr.head):
			return refuse("Pull request is in clean status")
		}
		return ordered("arm", func() error { h.arm(pr); return nil })
	case strings.Contains(in.Query, "dequeuePullRequest"):
		if !queued {
			return refuse("Pull request is not in the queue")
		}
		w.logf("the server takes pull request %d out of the queue", pr.number)
		h.takeOut(pr)
		return http.StatusOK, done, nil
	case strings.Contains(in.Query, "disablePullRequestAutoMerge"):
		if !pr.armed {
			return refuse("Can't disable auto-merge for this pull request")
		}
		w.logf("the server disarms pull request %d", pr.number)
		if queued {
			h.takeOut(pr)
		} else {
			pr.armed = false
			h.tellArmed(pr)
		}
		return http.StatusOK, done, nil
	}
	return 0, nil, errors.New("a GraphQL query that is not played: " + in.Query)
}

// Deliveries that only the server's loop needs. A night without a gate has none.

// queueRef is the branch that GitHub makes for an entry of the merge queue.
func (h *Hub) queueRef(s *suite) string {
	return fmt.Sprintf("gh-readonly-queue/%s/pr-%d-%s", mainBranch, s.pr.number, h.must(h.bare, "github", "rev-parse", s.sha+"^"))
}

func (h *Hub) webhookEntry(s *suite, reason string) {
	if h.w.gate == nil || s == nil {
		return
	}
	action := "checks_requested"
	if reason != "" {
		action = "destroyed"
	}
	payload := object{
		"action": action, "repository": h.repository(),
		"merge_group": object{"head_ref": "refs/heads/" + h.queueRef(s), "head_sha": s.sha, "base_sha": h.must(h.bare, "github", "rev-parse", s.sha+"^")},
	}
	if reason != "" {
		payload["reason"] = reason
	}
	h.w.ctl.webhook("merge_group", payload)
}

// webhookQueue says that a pull request is in the merge queue, or why it no longer
// is.
func (h *Hub) webhookQueue(pr *PullRequest, reason string) {
	if h.w.gate == nil {
		return
	}
	if reason == "" {
		h.webhookPR(pr, "enqueued")
		return
	}
	h.webhookPR(pr, "dequeued", "reason", reason)
}

// tellArmed says that GitHub merges a pull request when its checks pass, or no
// longer does, once after every change.
func (h *Hub) tellArmed(pr *PullRequest) {
	if h.w.gate == nil || pr.armed == pr.armedSaid || pr.state != "open" {
		return
	}
	action := "auto_merge_disabled"
	if pr.armedSaid = pr.armed; pr.armed {
		action = "auto_merge_enabled"
	}
	h.webhookPR(pr, action)
}

// reasonOf is GitHub's word for why something leaves the queue.
func reasonOf(why string) string {
	switch {
	case strings.Contains(why, "conflict"):
		return "MERGE_CONFLICT"
	case strings.Contains(why, "took it out"):
		return "MANUAL"
	case strings.Contains(why, "did not come"):
		return "CI_TIMEOUT"
	case strings.Contains(why, "failed"):
		return "CI_FAILURE"
	}
	return "BRANCH_PROTECTIONS"
}

// showGate adds what the runner's client reads of the server's statuses.
func (g *gateNight) show(pr *PullRequest, out *run.PullRequest) {
	if g == nil {
		return
	}
	out.DeployOrder = g.statusOn(pr.head, githubauth.DeployOrderStatus)
	if g.mutant == StatusChecked {
		switch s := g.statusOn(pr.head, reviewStatus); s {
		case "success":
		case "failure":
			out.Checks = append(out.Checks, run.Check{Name: reviewStatus, Attempt: 1, Conclusion: s, FinishedAt: g.w.now})
		default:
			out.Checks, out.ChecksDone = append(out.Checks, run.Check{Name: reviewStatus, Attempt: 1}), false
		}
		return
	}
	if g.Required {
		out.ReviewStatus = cmp.Or(g.statusOn(pr.head, reviewStatus), "pending")
	}
}
