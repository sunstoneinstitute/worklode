// cockpit_rank.go implements rule det-v1 from the WL-187 research spike
// (docs/research/cockpit-exception-ranking.md §6): order the cockpit's
// secondary concerns by root cause rather than the arbitrary order
// ListProjectWorkFacts happens to emit them in.
//
// A "root" is a blocker that carries no open blockers of its own — the thing
// someone could actually act on — found by following blocked-by edges up
// from each ready-and-blocked task's direct blockers (task or unfinished
// plan). One SecondaryConcern is emitted per root, ordered by (best priority
// among the tasks it transitively holds, its fan-out, the oldest held task's
// blocked-since), all computed in-memory over the ProjectWorkFacts
// assembleProjectCockpit already fetched: no new queries, no storage, no
// background loop (WL-REQ-32: assembly stays observed only by
// worklode_cockpit_projection_requests_total).
package api

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// blockerRef is one direct blocker edge read off a ready-and-blocked task's
// facts: either an open blocker task (from OpenBlockers) or an unfinished
// blocking plan with no task yet minted to name (from BlockingPlans,
// WL-REQ-175). id namespaces plan blockers as "plan:<docID>" — a form no real task
// id takes — so the two kinds never collide as map keys.
type blockerRef struct {
	isPlan bool
	id     string
	title  string
	state  string // task state, or plan status for a plan blocker
	doc    model.DocRef
	// since is when it began to hold what it was reached from, as far as the
	// records go: the newest of the edges in between. Zero when unknown.
	since time.Time
}

// directBlockers lists f's own direct blockers, task and plan alike, in the
// same fixed order blockerConcerns used to (open blockers, then blocking
// plans) — a stable base order that only matters for the deterministic
// tiebreaks below.
func directBlockers(f store.ProjectWorkFact) []blockerRef {
	out := make([]blockerRef, 0, len(f.OpenBlockers)+len(f.BlockingPlans))
	for _, b := range f.OpenBlockers {
		out = append(out, blockerRef{id: b.ID, title: b.Title, state: b.State, since: b.Since})
	}
	for _, p := range f.BlockingPlans {
		out = append(out, blockerRef{isPlan: true, id: "plan:" + strconv.FormatInt(p.ID, 10), title: p.Title, state: p.Status, doc: p.DocRef, since: p.Since})
	}
	return out
}

// concernRoot is one actionable root cause and everything det-v1 scores it
// on: the ready-and-blocked tasks it transitively holds (keyed by id — a
// task can be held by more than one root when its own blocked-by chain
// forks) and, to say who waits for whom, the direct parent -> children edges
// among them. fact is the root's own ProjectWorkFact when it is a task this
// project's facts cover; it stays nil for a cross-project blocker det-v1
// cannot see past, or for a plan root (which has no task to look up).
type concernRoot struct {
	ref      blockerRef
	fact     *store.ProjectWorkFact
	held     map[string]store.ProjectWorkFact
	children map[string][]store.ProjectWorkFact
	// since is the earliest moment from which it is known to hold one of them,
	// zero when no time is recorded.
	since time.Time
}

// rankedRoot is one root cause after det-v1's scoring, with the two scores
// the evidence sentence also reports. The cockpit renders these as
// SecondaryConcerns; the inbox (WL-REQ-347) reads root.held to place a task in
// its work buckets, which is why the ranking is exposed as roots and not
// only as its rendered form.
type rankedRoot struct {
	root   *concernRoot
	fanOut int
}

// rankSecondaryConcerns builds the cockpit's SecondaryConcerns per det-v1: one
// entry per root cause, ordered highest-signal first. Returns an empty (never
// nil) slice when the project has no ready-and-blocked task (§9 — an empty
// concern set is not an error case to special-case, just the natural result
// of an empty held set), plus rankConcernRoots' rootCauses call count.
func rankSecondaryConcerns(facts []store.ProjectWorkFact, now time.Time) ([]model.SecondaryConcern, int) {
	ranked, calls := rankConcernRoots(facts)
	out := make([]model.SecondaryConcern, 0, len(ranked))
	for _, s := range ranked {
		out = append(out, model.SecondaryConcern{
			Kind:  "blocker",
			Title: rootTitle(s.root),
			URL:   rootURL(s.root),
			Evidence: model.EvidenceSummary{
				Category: string(evidenceDeclared),
				Summary:  rootEvidence(s.root, s.fanOut, now),
			},
			Holds: heldTasks(s.root),
		})
	}
	return out, calls
}

// rankConcernRoots is det-v1 itself: find each ready-and-blocked task's root
// causes, score every root by (best held priority, fan-out, oldest
// blocked-since) with the root id as the final tiebreak, and return them
// highest-signal first, plus the total number of rootCauses invocations
// this pass took (worklode_cockpit_rootcauses_calls, metrics.go).
func rankConcernRoots(facts []store.ProjectWorkFact) ([]rankedRoot, int) {
	factsByID := make(map[string]store.ProjectWorkFact, len(facts))
	for _, f := range facts {
		factsByID[f.Task.ID] = f
	}

	var held []store.ProjectWorkFact
	for _, f := range facts {
		if model.DisplayState(f.Task.State, f.Blocked()) == "blocked" {
			held = append(held, f)
		}
	}
	if len(held) == 0 {
		return nil, 0
	}

	roots := map[string]*concernRoot{}
	rootFor := func(ref blockerRef) *concernRoot {
		r, ok := roots[ref.id]
		if ok {
			return r
		}
		r = &concernRoot{ref: ref, held: map[string]store.ProjectWorkFact{}, children: map[string][]store.ProjectWorkFact{}}
		if f, ok := factsByID[ref.id]; ok {
			cp := f
			r.fact = &cp
		}
		roots[ref.id] = r
		return r
	}

	memo := map[string][]blockerRef{}
	calls := 0
	for _, h := range held {
		for _, direct := range directBlockers(h) {
			// visited is path-based (reset per direct edge) and seeded with
			// h itself, so a blocked-by cycle that loops back to h cannot
			// recurse forever (§9). memo and calls are shared across the
			// whole pass (WL-840) — see rootCauses' doc comment.
			visited := map[string]bool{h.Task.ID: true}
			for _, rootRef := range rootCauses(direct, factsByID, visited, memo, &calls) {
				r := rootFor(rootRef)
				r.held[h.Task.ID] = h
				r.since = earlier(r.since, later(readySince(h), rootRef.since))
				r.children[direct.id] = append(r.children[direct.id], h)
			}
		}
	}

	type stat struct {
		root         *concernRoot
		bestPriority int
		fanOut       int
	}
	stats := make([]stat, 0, len(roots))
	for _, r := range roots {
		best := priorityRank("")
		for _, h := range r.held {
			if pr := priorityRank(h.Task.Priority); pr < best {
				best = pr
			}
		}
		stats = append(stats, stat{root: r, bestPriority: best, fanOut: len(r.held)})
	}

	// det-v1's score: (best priority, fan-out, oldest blocked-since), all
	// wanting the "biggest" value first, with the root's own id as the final
	// total tiebreak so two roots that score identically (§9) still land in
	// a fixed, repeatable order.
	slices.SortFunc(stats, func(a, b stat) int {
		if c := cmp.Compare(a.bestPriority, b.bestPriority); c != 0 {
			return c
		}
		if c := cmp.Compare(b.fanOut, a.fanOut); c != 0 {
			return c
		}
		if c := compareSince(a.root.since, b.root.since); c != 0 {
			return c
		}
		return cmp.Compare(a.root.ref.id, b.root.ref.id)
	})

	out := make([]rankedRoot, 0, len(stats))
	for _, s := range stats {
		out = append(out, rankedRoot{root: s.root, fanOut: s.fanOut})
	}
	return out, calls
}

// rootCauses returns the actionable root(s) reached by chasing blocked-by
// edges up from ref: itself, when ref carries no open blockers of its own
// (or is a plan, which this layer never chases past — no doc-blocks-doc
// facts are fetched here), when ref falls outside facts (a cross-project
// blocker det-v1 cannot see past), or when ref is already on the current
// chase path (a blocked-by cycle — named as its own root rather than
// recursed into forever, §9). Otherwise it recurses into ref's own direct
// blockers and returns their deduplicated roots.
//
// memo caches a node's fully-resolved result across every top-level call in
// one rankConcernRoots pass, without the time of the edge that led to the
// node, which the caller's path decides. On an acyclic graph this is path-independent:
// once a node's root causes are computed, they are the same regardless of
// which held task's chase reaches it, since the result is a pure function of
// the node and the graph below it. Under a cycle it is not path-independent
// in that strict sense — a visited[] hit returns whichever cycle member was
// on the specific path that reached it, so the cached value for a node
// inside a cycle can depend on which held task's walk resolved it first. It
// is still correct to cache and reuse: every such value is a genuine member
// of the same cycle (a visited[] hit is always a real ancestor on the
// current path), and which one gets pinned first is deterministic given one
// request's fixed fact order, so the result stays reproducible even though
// it is not the unique acyclic answer. Do not hoist this memo across
// requests or share it with a differently-ordered walk (e.g.
// concernPositions' own pass) on the strength of "path-independent" — that
// claim only holds off-cycle. This is what keeps the walk linear in the
// number of distinct nodes instead of exponential in the number of paths
// that reconverge on shared blockers — see WL-840. Deliberately not
// consulted before the visited/cycle check: that check is path-dependent and
// must run first every time.
//
// calls counts every invocation (memo hits and early returns included) for
// worklode_cockpit_rootcauses_calls (metrics.go) — a direct measure of this
// walk's cost, independent of how many of those calls the memo answered
// for free.
func rootCauses(ref blockerRef, factsByID map[string]store.ProjectWorkFact, visited map[string]bool, memo map[string][]blockerRef, calls *int) []blockerRef {
	*calls++
	if ref.isPlan {
		return []blockerRef{ref}
	}
	f, ok := factsByID[ref.id]
	if !ok || !f.Blocked() || visited[ref.id] {
		return []blockerRef{ref}
	}
	if cached, ok := memo[ref.id]; ok {
		return reachedAt(cached, ref.since)
	}
	visited[ref.id] = true
	defer delete(visited, ref.id)

	seen := map[string]int{}
	var out []blockerRef
	for _, next := range directBlockers(f) {
		for _, r := range rootCauses(next, factsByID, visited, memo, calls) {
			if i, ok := seen[r.id]; ok {
				out[i].since = earlier(out[i].since, r.since)
				continue
			}
			seen[r.id] = len(out)
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		// f.Blocked() is true, so directBlockers(f) is never empty here —
		// kept as a safety net so a chase can never return zero roots.
		out = []blockerRef{ref}
	}
	memo[ref.id] = out
	return reachedAt(out, ref.since)
}

// reachedAt is roots as held from one edge further down, added at since: no
// root holds what is below an edge before that edge exists.
func reachedAt(roots []blockerRef, since time.Time) []blockerRef {
	out := slices.Clone(roots)
	for i := range out {
		out[i].since = later(out[i].since, since)
	}
	return out
}

// earlier and later compare two recorded times, where zero is an unknown one
// and the other then stands.
func earlier(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// compareSince orders the longest known first and an unknown time last.
func compareSince(a, b time.Time) int {
	switch {
	case a.IsZero() && b.IsZero():
		return 0
	case a.IsZero():
		return 1
	case b.IsZero():
		return -1
	}
	return a.Compare(b)
}

// readySince is when h last became ready: its newest state transition, or its
// creation when it never had one, since a task that was not created ready has
// one. Zero when neither is recorded.
func readySince(h store.ProjectWorkFact) time.Time {
	if h.StateEvent == nil {
		return h.Task.CreatedAt
	}
	return h.StateEvent.At
}

// rootTitle and rootURL name the root the way the rest of the cockpit names
// a task or a plan: rootTitle prefers the root's own fetched fact (the
// current title) and falls back to the blocker reference's title for a
// cross-project blocker det-v1 never looked up.
func rootTitle(r *concernRoot) string {
	if r.ref.isPlan {
		return r.ref.title
	}
	if r.fact != nil {
		return string(r.fact.Task.Title)
	}
	return r.ref.title
}

// A numbered plan is linked by its reference: the page answers its row id only
// while a document has no number.
func rootURL(r *concernRoot) string {
	if r.ref.isPlan {
		if d := r.ref.doc; d.Ref != "" && d.Ref != d.Slug {
			return "/docs/" + d.Ref
		}
		return model.DocPageURL(r.ref.doc.ID)
	}
	return "/tasks/" + r.ref.id
}

// rootEvidence templates det-v1's evidence from the computation, e.g. "WL-66
// is ready and not claimed. It has held up 4 tasks for 7 days.". It says
// nothing about the time when none is recorded. It is never
// AI-produced, so its category stays declared (WL-REQ-329 reserves recommended
// for that). Which tasks those are is heldTasks' answer.
func rootEvidence(r *concernRoot, fanOut int, now time.Time) string {
	out := fmt.Sprintf("%s It has held up %s", rootHeader(r), pluralCount(fanOut, "task"))
	if r.since.IsZero() {
		return out + "."
	}
	return out + " for " + humanAge(now.Sub(r.since)) + "."
}

// rootHeader is the evidence's first sentence, naming the root: a plan root
// names its status, a task root this project's facts cover names its state and
// whether an active lease claims it, and a task root outside those facts
// (cross-project) falls back to the state named on the blocker reference
// itself.
func rootHeader(r *concernRoot) string {
	switch {
	case r.ref.isPlan:
		return fmt.Sprintf("The plan %s is %s.", cmp.Or(r.ref.doc.Ref, r.ref.doc.Slug), stateWords(r.ref.state))
	case r.fact != nil:
		claimed := "not claimed"
		if r.fact.Lease != nil {
			claimed = "claimed"
		}
		return fmt.Sprintf("%s is %s and %s.", r.ref.id, stateWords(r.fact.Task.State), claimed)
	default:
		return fmt.Sprintf("%s is %s.", r.ref.id, stateWords(r.ref.state))
	}
}

// stateWords is a stored state as a sentence says it: "in review", "a draft".
func stateWords(state string) string {
	if state == "draft" {
		return "a draft"
	}
	return strings.ReplaceAll(state, "_", " ")
}

// heldTasks lists the tasks r transitively holds, most urgent first, each with
// the tasks it waits for on the way to r. A task held up by r itself carries
// none, so the list still says who waits for whom.
func heldTasks(r *concernRoot) []model.HeldTask {
	waitsFor := map[string][]string{}
	for parent, children := range r.children {
		if parent == r.ref.id {
			continue
		}
		for _, c := range children {
			if !slices.Contains(waitsFor[c.Task.ID], parent) {
				waitsFor[c.Task.ID] = append(waitsFor[c.Task.ID], parent)
			}
		}
	}
	held := slices.SortedFunc(maps.Values(r.held), func(a, b store.ProjectWorkFact) int {
		return cmp.Or(cmp.Compare(priorityRank(a.Task.Priority), priorityRank(b.Task.Priority)), cmp.Compare(a.Task.ID, b.Task.ID))
	})
	out := make([]model.HeldTask, 0, len(held))
	for _, h := range held {
		on := waitsFor[h.Task.ID]
		slices.Sort(on)
		out = append(out, model.HeldTask{
			ID: h.Task.ID, Title: string(h.Task.Title), URL: "/tasks/" + h.Task.ID, Priority: h.Task.Priority, WaitsFor: on,
		})
	}
	return out
}

// priorityRank maps a task priority to its sort weight, lower (more urgent)
// first — the same fixed order ListProjectWorkFacts' own SQL and
// internal/store's ranking use, duplicated here because it is a two-line
// mapping, not a shared type worth threading a new export for.
func priorityRank(p string) int {
	switch p {
	case "critical":
		return 0
	case "high":
		return 1
	case "medium":
		return 2
	case "low":
		return 3
	default:
		return 4
	}
}

// pluralCount and humanAge render det-v1's evidence sentence's two counted
// quantities in fixed, simple English — "1 task"/"2 tasks",
// "1 day"/"7 days"/"3 hours" — never a raw duration string.
func pluralCount(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func humanAge(d time.Duration) string {
	if d < time.Hour {
		return "less than an hour"
	}
	if d < 24*time.Hour {
		return pluralCount(int(d.Hours()), "hour")
	}
	return pluralCount(int(d.Hours()/24), "day")
}
