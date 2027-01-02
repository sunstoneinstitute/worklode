package designdoc

import (
	"fmt"
	"sort"
	"strings"
)

// TodoItem is one unit of work remaining before a spec is fully implemented
// (WL-REQ-186). Every item is typed by the act that discharges it, because
// that act decides who can perform it.
//
// Anchor and Anchors are disjoint, and which is filled says what shape the
// item is: a plan-level item is attributed to one section and fills Anchor;
// an unplanned item collapses a document's whole planning gap and
// fills Anchors; the document-level acceptance item fills neither. Heading
// follows the same split — the section's heading on a plan-level item, the
// document's title on the other two.
type TodoItem struct {
	Type    string   // unplanned | plan-draft | unexecuted | blocked
	Doc     string   // ref of the spec the item belongs to
	Anchor  string   // "sec-9.2"; empty on a document-level item
	Anchors []string // the sections a collapsed unplanned item names, in document order
	Heading string   // section heading on a plan-level item, document title otherwise
	Plan    string   // the plan's ref; empty for unplanned
	Tasks   []string // the plan's still-open minted tasks; empty when it minted none
	Detail  string   // one line naming why
}

// The item types of WL-REQ-191's table.
const (
	TodoUnplanned  = "unplanned"  // no plan covers the section
	TodoPlanDraft  = "plan-draft" // a draft plan covers it: it waits for its last approval or its owner
	TodoUnexecuted = "unexecuted" // covering plan accepted, task absent or open
	TodoBlocked    = "blocked"    // covering plan accepted, a required plan is not discharged
)

// Diagnostics is the footer: what the walk did not do, and why an answer may
// be narrower than the question.
type Diagnostics struct {
	Unfollowed []string // requires edges not walked (no Deps, or target outside the corpus)
	Cycles     []string // requires cycles met during the walk
	Notes      []string // degradations, e.g. no closure lookup
}

// ExecutionTask is one task a plan's acceptance minted (WL-REQ-172), as this
// walk needs to read it. Closed is the server's per-repo answer, never a
// state string (WL-REQ-186), so this package never derives it; State is kept
// only to tell a minted-but-unpublished `draft` task from a claimable one,
// which is a different act to ask for, not a different closure.
type ExecutionTask struct {
	ID     string
	State  string
	Closed bool
}

// TodoOptions configures one walk. Tasks is the injected plan → minted-tasks
// lookup, keyed by the plan's ref: a plan's tasks are the rows carrying its
// `plan_doc` (WL-REQ-172), which only the backbone holds. A nil Tasks is the offline case — the planning half still answers
// and every plan's execution state reads as unknown.
type TodoOptions struct {
	Deps  bool
	Tasks func(planRef string) []ExecutionTask
}

// Todo walks one spec's current sections, the plans covering them, and those
// plans' execution tasks, and returns one ordered work list (WL-REQ-186).
//
// ref names the spec ("WL-SPEC-77"); a "#sec-N" fragment is ignored, since
// the walk is always whole-document. NO-SPEC is an error
// rather than an empty run: an empty list means the spec is finished, and
// nothing else may print one.
func Todo(docs []CorpusDoc, ref string, opts TodoOptions) ([]TodoItem, Diagnostics, error) {
	w := newTodoWalk(docs, opts)
	start, err := w.resolve(ref)
	if err != nil {
		return nil, Diagnostics{}, err
	}
	// A covers target naming no document in the corpus files its claim under
	// a key no section queries, so the sections it names read as unplanned.
	// That is a resolution failure, not a planning gap — say so rather than
	// let it pass as data (WL-756).
	for _, u := range w.ix.UnresolvedTargets() {
		w.diag.Notes = append(w.diag.Notes,
			u+", which names no document in this corpus: the sections it claims read as unplanned")
	}
	if opts.Tasks == nil {
		w.diag.Notes = append(w.diag.Notes,
			"no task lookup: every plan's execution state reads as unknown, "+
				"and no `blocked` item is emitted (WL-REQ-191)")
	}
	w.walk(start)
	return w.ordered(), w.diag, nil
}

// rankedItem is one item with its sort key: topological rank over plan
// requires first, then the order documents were walked in, then the spec's
// own section document order (WL-REQ-186).
type rankedItem struct {
	item     TodoItem
	rank     int
	docOrder int
	position int // negative for a document-level item, so it leads its document
}

// Positions ahead of any section, ordering a document's document-level items
// among themselves: the acceptance decision leads, then the collapsed
// planning gaps — nothing blocks writing a plan — then the plan items in the
// document's own section order (WL-REQ-186).
const (
	posAcceptance = -2
	posUnplanned  = -1
)

type todoWalk struct {
	opts        TodoOptions
	byRef       map[string]CorpusDoc
	ix          *PlanIndex
	visited     map[string]bool
	docOrder    map[string]int
	decidedPlan map[string]bool // a plan owes at most one item, whatever it covers
	rankCache   map[string]int
	items       []rankedItem
	diag        Diagnostics
}

func newTodoWalk(docs []CorpusDoc, opts TodoOptions) *todoWalk {
	w := &todoWalk{
		opts:        opts,
		byRef:       make(map[string]CorpusDoc, len(docs)),
		ix:          NewPlanIndex(docs),
		visited:     make(map[string]bool),
		docOrder:    make(map[string]int),
		decidedPlan: make(map[string]bool),
		rankCache:   make(map[string]int),
	}
	for _, d := range docs {
		w.byRef[d.Ref] = d
	}
	return w
}

// resolve checks that the ref the caller named addresses a spec this corpus
// holds, and returns it without its fragment.
func (w *todoWalk) resolve(ref string) (string, error) {
	base, _ := SplitFragment(strings.TrimSpace(ref))
	if base == "" {
		return "", fmt.Errorf("no document reference given")
	}
	if base == "NO-SPEC" {
		return "", NoSpecError(ref)
	}
	d, ok := w.byRef[base]
	if !ok {
		return "", fmt.Errorf("%s: no such document in this corpus", ref)
	}
	if d.Kind == "plan" {
		return "", fmt.Errorf("%s is a plan; this walk starts from a spec", ref)
	}
	return base, nil
}

// walk visits start and, under Deps, everything it transitively requires.
// The requires graph may contain cycles — 025 and 026 require each other —
// so a revisit is recorded and the walk continues rather than failing.
func (w *todoWalk) walk(start string) {
	queue := []string{start}
	w.visited[start] = true
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		w.docOrder[cur] = len(w.docOrder)
		w.emitDoc(cur)
		for _, req := range w.requires(cur) {
			if !w.opts.Deps {
				w.diag.Unfollowed = appendUnique(w.diag.Unfollowed,
					fmt.Sprintf("%s requires %s", cur, req))
				continue
			}
			if d, ok := w.byRef[req]; !ok || d.Kind == "plan" {
				w.diag.Unfollowed = appendUnique(w.diag.Unfollowed,
					fmt.Sprintf("%s requires %s, which is not a spec in this corpus",
						cur, req))
				continue
			}
			if w.visited[req] {
				if cycle := w.cycleThrough(req, cur); cycle != "" {
					w.diag.Cycles = appendUnique(w.diag.Cycles, cycle)
				}
				continue
			}
			w.visited[req] = true
			queue = append(queue, req)
		}
	}
}

// requires returns a document's outgoing requires targets, in the order its
// Edges list them.
func (w *todoWalk) requires(ref string) []string {
	var out []string
	for _, e := range w.byRef[ref].Edges {
		if e.Rel != "requires" || e.Target == "" || e.Target == "NO-SPEC" {
			continue
		}
		out = append(out, e.Target)
	}
	return out
}

// cycleThrough renders the requires cycle closed by the edge from -> to,
// or "" when the two are merely reachable by different routes. The node list
// is rotated to start at its lexicographically smallest member so the same
// loop renders identically whichever edge closed it.
func (w *todoWalk) cycleThrough(from, to string) string {
	nodes := w.requiresPath(from, to)
	if nodes == nil {
		return ""
	}
	smallest := 0
	for i, n := range nodes {
		if n < nodes[smallest] {
			smallest = i
		}
	}
	rotated := append(append([]string{}, nodes[smallest:]...), nodes[:smallest]...)
	return strings.Join(append(rotated, rotated[0]), " -> ")
}

// requiresPath returns the shortest requires path from `from` to `to`
// inclusive, or nil when there is none. Neighbours are visited in Edges
// order, so the answer does not move run to run.
func (w *todoWalk) requiresPath(from, to string) []string {
	prev := map[string]string{from: ""}
	queue := []string{from}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == to {
			var out []string
			for n := cur; n != ""; n = prev[n] {
				out = append([]string{n}, out...)
			}
			return out
		}
		for _, next := range w.requires(cur) {
			if _, seen := prev[next]; seen {
				continue
			}
			prev[next] = cur
			queue = append(queue, next)
		}
	}
	return nil
}

// emitDoc contributes one document's items: the acceptance decision a draft
// owes, and one pass over its current sections.
func (w *todoWalk) emitDoc(docRef string) {
	d := w.byRef[docRef]
	if d.Status == "draft" {
		// WL-REQ-186: the acceptance item leads the list, it does not replace
		// it. WL-REQ-193's "a draft spec is not yet owed planning" is the right
		// rule for the corpus-wide --needs-planning sweep, and the wrong one
		// here — naming one document is itself the statement that this spec
		// is worth asking about, so the caller gets its sections whatever
		// the header says. posAcceptance ranks it ahead of them.
		w.add(rankedItem{
			item: TodoItem{
				Type: TodoPlanDraft, Doc: docRef, Heading: d.Title,
				Detail: "document is draft: acceptance is the first act (WL-REQ-191)",
			},
			docOrder: w.docOrder[docRef], position: posAcceptance,
		})
	}
	if d.Status == "superseded" {
		w.diag.Notes = append(w.diag.Notes,
			fmt.Sprintf("%s is superseded: none of its sections still state the design",
				docRef))
		return
	}
	var unplanned []string
	for _, sec := range d.Sections {
		// Only a covered kind is owed a plan (WL-REQ-191).
		if sec.Kind != "" && !RuleKindCovered(sec.Kind) {
			continue
		}
		if w.emitSection(docRef, sec) {
			unplanned = append(unplanned, sec.Anchor)
		}
	}
	w.emitGap(docRef, d.Title, TodoUnplanned, unplanned, posUnplanned)
}

// emitGap records a document's whole planning gap of one type as a single
// item naming its anchors. Writing a plan is one act and one plan covers many
// sections, exactly as executing a plan is one act however many sections it
// covers (WL-REQ-186) — emitting one item per section buried the executable
// tail of this corpus's own answers under fifty-odd section names.
func (w *todoWalk) emitGap(docRef, title, typ string, anchors []string, position int) {
	if len(anchors) == 0 {
		return
	}
	w.add(rankedItem{
		item: TodoItem{
			Type: typ, Doc: docRef, Anchors: anchors, Heading: title,
			Detail: gapDetail(typ, len(anchors)),
		},
		docOrder: w.docOrder[docRef], position: position,
	})
}

// gapDetail is a collapsed item's one-line reason. The CLI prints it
// verbatim, so it has to read correctly at one section and at fifty — hence the verb
// and the pronoun varying with the count, rather than a bare count pasted
// into one fixed sentence.
func gapDetail(typ string, n int) string {
	if n == 1 {
		return "1 section has no covering plan"
	}
	return fmt.Sprintf("%d sections have no covering plan", n)
}

// emitSection emits one section's plan-level items and reports whether the
// section is unplanned, which emitDoc collapses into one item per document.
func (w *todoWalk) emitSection(docRef string, sec SectionMeta) bool {
	// No item type here names a deferred section, so a deferred section
	// yields no item.
	outcome, covering, _ := w.ix.Section(docRef, sec.Anchor)

	// Every accepted covering plan is descended into, whatever the section's
	// outcome: the unexecuted and blocked rows key on the plan's status. A
	// draft covering plan yields a plan-draft item, and the section is not
	// unplanned: the pending act is accepting that plan.
	for _, plan := range covering {
		if plan.Status == "draft" || plan.Status == "accepted" {
			// A cycle is a corpus fact — independent of the plan's status,
			// of whether the plan owes an item, and of whether a closure
			// lookup is available — so it is noted before any of those are
			// decided.
			w.notePlanCycles(plan.Ref)
		}
		switch plan.Status {
		case "draft":
			w.emitPlan(docRef, sec, plan, TodoPlanDraft,
				"plan is draft: the last approval after lode doc submit accepts it, or its owner does with lode doc accept (WL-REQ-1659)")
		case "accepted":
			w.emitAcceptedPlan(docRef, sec, plan)
		}
		// A superseded or executed plan is done: the work it covered is done.
	}
	return outcome == Unplanned && len(covering) == 0
}

// emitAcceptedPlan decides what an accepted covering plan still owes:
// nothing when every task it minted is closed, `blocked` when a plan it
// requires is not itself discharged, `unexecuted` otherwise.
func (w *todoWalk) emitAcceptedPlan(docRef string, sec SectionMeta, plan CoveringPlan) {
	if w.decidedPlan[plan.Ref] {
		return
	}
	tasks := w.tasksOf(plan.Ref)
	if w.executed(tasks) {
		w.decidedPlan[plan.Ref] = true
		return
	}
	// Offline, `blocked` is not emitted at all (WL-REQ-186): it is a statement
	// about another plan's task state, which is precisely what is
	// unavailable. Letting it through would make an item's type depend on
	// the caller's connectivity, so the same corpus would describe the same
	// work differently from a laptop on a train.
	if w.opts.Tasks != nil {
		if blockers := w.blockers(plan.Ref); len(blockers) > 0 {
			w.emitPlan(docRef, sec, plan, TodoBlocked,
				"requires "+strings.Join(blockers, ", ")+", not discharged")
			return
		}
	}
	w.emitPlan(docRef, sec, plan, TodoUnexecuted, w.executionDetail(tasks))
}

// executionDetail says why an accepted plan still owes work, in the terms
// WL-REQ-172 leaves it: the tasks its acceptance minted. Minting none is the
// one case that reads as a defect. Every other line names the open ones and
// marks those still `draft`, because a draft task is minted work nobody can
// claim yet — publishing it is a different act from executing it, and a
// reader who cannot tell the two apart re-plans work that already exists.
func (w *todoWalk) executionDetail(tasks []ExecutionTask) string {
	if w.opts.Tasks == nil {
		return "execution state unknown: no task lookup"
	}
	if len(tasks) == 0 {
		return "plan minted no execution task"
	}
	var open, draft []string
	for _, t := range tasks {
		if t.Closed {
			continue
		}
		open = append(open, t.ID)
		if t.State == "draft" {
			draft = append(draft, t.ID)
		}
	}
	if len(draft) == len(open) {
		return fmt.Sprintf("%s minted, still draft: %s",
			plural(len(open), "task"), taskIDList(open))
	}
	detail := fmt.Sprintf("%s open: %s", plural(len(open), "task"), taskIDList(open))
	if len(draft) > 0 {
		detail += fmt.Sprintf(" (%d draft)", len(draft))
	}
	return detail
}

// listedTasks bounds the ids one detail line names. A plan mints a dozen
// tasks; naming all of them wraps the line, and the count is the part that
// carries.
const listedTasks = 3

func taskIDList(ids []string) string {
	if len(ids) <= listedTasks {
		return strings.Join(ids, ", ")
	}
	return fmt.Sprintf("%s, +%d more",
		strings.Join(ids[:listedTasks], ", "), len(ids)-listedTasks)
}

// plural renders a count with its noun, "s" added past one.
func plural(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// emitPlan records one plan-level item, attributed to the first section of
// this spec the plan covers. Every item in WL-REQ-186 is typed by the act that
// discharges it, and accepting or executing a plan is one act — so a plan
// covering six sections owes one item, not six identical rows.
func (w *todoWalk) emitPlan(docRef string, sec SectionMeta, plan CoveringPlan, typ, detail string) {
	if w.decidedPlan[plan.Ref] {
		return
	}
	w.decidedPlan[plan.Ref] = true
	w.add(rankedItem{
		item: TodoItem{
			Type: typ, Doc: docRef, Anchor: sec.Anchor, Heading: sec.Heading,
			Plan: plan.Ref, Tasks: openTaskIDs(w.tasksOf(plan.Ref)), Detail: detail,
		},
		rank:     w.planRank(plan.Ref),
		docOrder: w.docOrder[docRef],
		position: sec.Position,
	})
}

func (w *todoWalk) add(it rankedItem) {
	w.items = append(w.items, it)
}

// tasksOf is the set of tasks the plan's acceptance minted (WL-REQ-172), read
// from the injected lookup. Offline there is no set to read, which is never
// evidence that the plan minted none.
func (w *todoWalk) tasksOf(planRef string) []ExecutionTask {
	if w.opts.Tasks == nil {
		return nil
	}
	return w.opts.Tasks(planRef)
}

// executed reports whether a plan's minted tasks leave no work: at least one
// task, every one of them closed. An empty set is not execution — it is
// either a plan whose acceptance minted nothing, or an offline walk that
// cannot see the tasks — and neither is evidence of closure.
func (w *todoWalk) executed(tasks []ExecutionTask) bool {
	if len(tasks) == 0 {
		return false
	}
	for _, t := range tasks {
		if !t.Closed {
			return false
		}
	}
	return true
}

// openTaskIDs names the minted tasks that still carry work.
func openTaskIDs(tasks []ExecutionTask) []string {
	var out []string
	for _, t := range tasks {
		if !t.Closed {
			out = append(out, t.ID)
		}
	}
	return out
}

// blockers lists the plans planRef requires that are not themselves
// discharged, by ref. Non-plan requires targets are another spec's business,
// not this plan's blocker.
func (w *todoWalk) blockers(planRef string) []string {
	var out []string
	for _, req := range w.requires(planRef) {
		d, ok := w.byRef[req]
		if !ok || d.Kind != "plan" || w.planDischarged(req) {
			continue
		}
		out = append(out, req)
	}
	return out
}

// notePlanCycles records any requires cycle planRef sits on. A plan cycle
// makes each member block the other forever, and silent mutual blocking is
// indistinguishable from real ordering — the same reasoning that puts a
// spec-level cycle in the footer (WL-REQ-186).
func (w *todoWalk) notePlanCycles(planRef string) {
	for _, req := range w.requires(planRef) {
		if d, ok := w.byRef[req]; !ok || d.Kind != "plan" {
			continue
		}
		if cycle := w.cycleThrough(req, planRef); cycle != "" {
			w.diag.Cycles = appendUnique(w.diag.Cycles, cycle)
		}
	}
}

// planDischarged reports whether a required plan is done: superseded or executed,
// or accepted with a closed execution task. A plan outside the corpus cannot
// be judged and is not treated as a blocker.
func (w *todoWalk) planDischarged(planRef string) bool {
	d, ok := w.byRef[planRef]
	if !ok {
		return true
	}
	switch d.Status {
	case "superseded", "executed":
		return true
	case "accepted":
		return w.executed(w.tasksOf(planRef))
	}
	return false
}

// planRank is the plan's depth in the requires graph over plans: 0 for one
// that requires nothing, otherwise one more than the deepest plan it
// requires. The on-stack guard exists because requires cycles are legal —
// WL-REQ-186 says the graph may contain them and reports one rather than
// failing. A reader who meets one is better served by an order than by a
// hang.
func (w *todoWalk) planRank(planRef string) int {
	return w.rankOf(planRef, map[string]bool{})
}

// rankOf memoizes the depth. Ranks within a cycle depend on which member the
// recursion entered from, so they are arbitrary — but the entry point is
// fixed by the walk, so they are the same arbitrary ranks every run, which is
// what the ordering guarantee needs.
func (w *todoWalk) rankOf(planRef string, onStack map[string]bool) int {
	if r, ok := w.rankCache[planRef]; ok {
		return r
	}
	if onStack[planRef] {
		return 0
	}
	onStack[planRef] = true
	defer delete(onStack, planRef)

	rank := 0
	for _, req := range w.requires(planRef) {
		if d, ok := w.byRef[req]; !ok || d.Kind != "plan" {
			continue
		}
		if r := w.rankOf(req, onStack) + 1; r > rank {
			rank = r
		}
	}
	w.rankCache[planRef] = rank
	return rank
}

// ordered sorts the collected items into the execution queue WL-REQ-186
// specifies: topologically over plan requires, ties broken by document walk
// order, then the spec's own section order. The sort is stable, so plans on
// one section keep the order the corpus lists them in.
func (w *todoWalk) ordered() []TodoItem {
	sort.SliceStable(w.items, func(i, j int) bool {
		a, b := w.items[i], w.items[j]
		switch {
		case a.rank != b.rank:
			return a.rank < b.rank
		case a.docOrder != b.docOrder:
			return a.docOrder < b.docOrder
		default:
			return a.position < b.position
		}
	})
	if len(w.items) == 0 {
		return nil
	}
	out := make([]TodoItem, len(w.items))
	for i, it := range w.items {
		out[i] = it.item
	}
	return out
}

// appendUnique appends s unless xs already holds it.
func appendUnique(xs []string, s string) []string {
	for _, x := range xs {
		if x == s {
			return xs
		}
	}
	return append(xs, s)
}
