package designdoc_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
)

// spec builds one spec whose sections are anchored sec-1, sec-2, … and headed
// First, Second, ….
func spec(ref, status string, sections int, edges ...designdoc.EdgeMeta) designdoc.CorpusDoc {
	d := designdoc.CorpusDoc{Ref: ref, Kind: "spec", Status: status, Title: ref + " title", Edges: edges}
	for i, heading := range []string{"First", "Second"}[:sections] {
		d.Sections = append(d.Sections, designdoc.SectionMeta{
			Anchor: fmt.Sprintf("sec-%d", i+1), Heading: heading, Depth: 2, Position: i,
		})
	}
	return d
}

// corpus is the documents one walk reads, in the order it is handed them.
func corpus(docs ...designdoc.CorpusDoc) []designdoc.CorpusDoc { return docs }

// renderItems reduces items to one comparable line each: everything but the
// Detail prose, which tests assert on separately when it matters.
func renderItems(items []designdoc.TodoItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		where := it.Anchor
		if len(it.Anchors) > 0 {
			where = strings.Join(it.Anchors, ",")
		}
		out[i] = fmt.Sprintf("%s %s#%s plan=%s tasks=%s", it.Type, it.Doc, where, it.Plan, strings.Join(it.Tasks, ","))
	}
	return out
}

func checkItems(t *testing.T, got []designdoc.TodoItem, want []string) {
	t.Helper()
	lines := renderItems(got)
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("items =\n  %s\nwant\n  %s", strings.Join(lines, "\n  "), strings.Join(want, "\n  "))
	}
}

const todoSpecRef = "WL-SPEC-1"

// taskSet is a fixture's whole tracker: the tasks each plan's acceptance
// minted, keyed by the plan's ref. A plan the map does not name minted none,
// which is a real state and not a gap.
type taskSet = map[string][]designdoc.ExecutionTask

// planTasks is the lookup Todo takes. A non-nil one is the online case,
// whatever it answers; TodoOptions{} alone is offline.
func planTasks(byPlan taskSet) func(string) []designdoc.ExecutionTask {
	return func(planRef string) []designdoc.ExecutionTask { return byPlan[planRef] }
}

// open, draft and closed build one plan's minted tasks: claimable work,
// minted-but-unpublished work, and the server's "nothing left to own".
func open(ids ...string) []designdoc.ExecutionTask   { return mint("ready", false, ids) }
func draft(ids ...string) []designdoc.ExecutionTask  { return mint("draft", false, ids) }
func closed(ids ...string) []designdoc.ExecutionTask { return mint("merged", true, ids) }

func mint(state string, isClosed bool, ids []string) []designdoc.ExecutionTask {
	out := make([]designdoc.ExecutionTask, len(ids))
	for i, id := range ids {
		out[i] = designdoc.ExecutionTask{ID: id, State: state, Closed: isClosed}
	}
	return out
}

func TestTodoUnplannedSectionsCollapse(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2))
	items, diag, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	// One item for the document, not one per section: writing a plan is a
	// single act and one plan covers many sections (WL-REQ-186).
	checkItems(t, items, []string{"unplanned " + todoSpecRef + "#sec-1,sec-2 plan= tasks="})
	if items[0].Anchor != "" {
		t.Errorf("Anchor = %q, want empty on a collapsed item", items[0].Anchor)
	}
	// Heading is the document's title on a collapsed item, and the section's
	// on a plan-level one (asserted in TestTodoUnexecuted).
	if items[0].Heading != "WL-SPEC-1 title" {
		t.Errorf("Heading = %q, want the document title", items[0].Heading)
	}
	if len(diag.Unfollowed) != 0 || len(diag.Cycles) != 0 {
		t.Errorf("diagnostics = %+v, want empty", diag)
	}
}

// A section whose rule is not a requirement is owed no plan and yields no
// item (WL-REQ-191).
func TestTodoSkipsNonRequirements(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2))
	docs[0].Sections[1].Kind = "invariant"
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{"unplanned " + todoSpecRef + "#sec-1 plan= tasks="})
}

// A deferred section (WL-RULE-202, WL-REQ-186) emits no item: the item types are each
// discharged by an act this document's own plans can perform, and the next
// act on a deferred section belongs to its named owner, not to writing a
// plan here. This is the WL-290 regression case: before defers was indexed by
// NewPlanIndex, this section read as `unplanned` and produced a (wrong)
// unplanned item; it must not now silently produce a mis-typed one either.
func TestTodoDeferredEmitsNothing(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2), plan("WL-PLAN-1", "accepted",
		defers(todoSpecRef+"#sec-1", "WL-SPEC-6"), defers(todoSpecRef+"#sec-2", "WL-SPEC-6")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": open("WL-1")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, nil)
}

// A *draft* plan's `defers` claim binds nothing yet: the section is still
// unplanned.
func TestTodoDraftDefersIsStillUnplanned(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2), plan("WL-PLAN-1", "draft",
		defers(todoSpecRef+"#sec-1", "WL-SPEC-6"), defers(todoSpecRef+"#sec-2", "WL-SPEC-6")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{"unplanned " + todoSpecRef + "#sec-1,sec-2 plan= tasks="})
}

func TestTodoPlanDraftReplacesTheSectionGap(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2), plan("WL-PLAN-1", "draft", covers(todoSpecRef+"#sec-1")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	// The collapsed gap ranks ahead of the document's plan items: nothing
	// blocks writing a plan (WL-REQ-186).
	checkItems(t, items, []string{
		"unplanned " + todoSpecRef + "#sec-2 plan= tasks=",
		"plan-draft " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=",
	})
}

func TestTodoUnexecuted(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1")),
		plan("WL-PLAN-2", "accepted", covers(todoSpecRef+"#sec-2")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-2": open("WL-2")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{
		"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=",
		"unexecuted " + todoSpecRef + "#sec-2 plan=WL-PLAN-2 tasks=WL-2",
	})
	if items[0].Heading != "First" {
		t.Errorf("Heading = %q, want the section heading on a plan-level item", items[0].Heading)
	}

	// Closing WL-2 discharges b entirely; a still names no task.
	items, _, err = designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-2": closed("WL-2")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks="})
}

// One accepted plan covering several sections owes one execution item, not
// one per section: executing it is a single act.
func TestTodoUnexecutedIsPerPlan(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1"), covers(todoSpecRef+"#sec-2")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": open("WL-1")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=WL-1"})
}

func TestTodoSupersededPlanEmitsNothing(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "superseded", covers(todoSpecRef+"#sec-1"), covers(todoSpecRef+"#sec-2")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, nil)
}

func TestTodoBlockedByUndischargedRequirement(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1"), requires("WL-PLAN-2")),
		plan("WL-PLAN-2", "accepted", covers(todoSpecRef+"#sec-2")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": open("WL-1"), "WL-PLAN-2": open("WL-2")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	// b ranks before a: a requires it, and topological order beats the
	// spec's own section order.
	checkItems(t, items, []string{
		"unexecuted " + todoSpecRef + "#sec-2 plan=WL-PLAN-2 tasks=WL-2",
		"blocked " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=WL-1",
	})
	if !strings.Contains(items[1].Detail, "WL-PLAN-2") {
		t.Errorf("blocked Detail = %q, want it to name the blocking plan", items[1].Detail)
	}

	// Closing b's task discharges it, so a is merely unexecuted.
	items, _, err = designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": open("WL-1"), "WL-PLAN-2": closed("WL-2")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=WL-1"})
}

// A draft spec leads with the acceptance decision and still reports its
// sections: the item ranks first, it does not replace the walk (WL-REQ-186).
func TestTodoDraftSpecLeadsWithAcceptanceItem(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "draft", 2))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{
		"plan-draft " + todoSpecRef + "# plan= tasks=",
		"unplanned " + todoSpecRef + "#sec-1,sec-2 plan= tasks=",
	})
}

// The acceptance item leads its document's collapsed planning gap, which in
// turn leads its plan items — the three document-level ranks in order.
func TestTodoDraftSpecAcceptanceItemIsFirst(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "draft", 2), plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": open("WL-1")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{
		"plan-draft " + todoSpecRef + "# plan= tasks=",
		"unplanned " + todoSpecRef + "#sec-2 plan= tasks=",
		"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=WL-1",
	})
	if items[0].Anchor != "" || len(items[0].Anchors) != 0 {
		t.Errorf("leading item addresses %q/%v, want the document itself", items[0].Anchor, items[0].Anchors)
	}
}

// A superseded document contributes no sections at all, and says so rather
// than reporting an unexplained empty list.
func TestTodoSupersededSpec(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "superseded", 2))
	items, diag, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, nil)
	if len(diag.Notes) == 0 {
		t.Error("Notes is empty, want the superseded document noted")
	}
}

// requiringPair is two specs that require each other, the first of them also
// requiring a spec the corpus does not hold.
func requiringPair() []designdoc.CorpusDoc {
	return corpus(
		spec(todoSpecRef, "accepted", 1, requires("WL-SPEC-2"), requires("WL-SPEC-3")),
		spec("WL-SPEC-2", "accepted", 1, requires(todoSpecRef)),
	)
}

func TestTodoWithoutDepsListsUnfollowed(t *testing.T) {
	docs := requiringPair()
	items, diag, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{"unplanned " + todoSpecRef + "#sec-1 plan= tasks="})
	// Every outgoing edge, not just the first: the narrower answer must
	// never be mistaken for the whole one.
	want := []string{
		"WL-SPEC-1 requires WL-SPEC-2",
		"WL-SPEC-1 requires WL-SPEC-3",
	}
	if strings.Join(diag.Unfollowed, "|") != strings.Join(want, "|") {
		t.Errorf("Unfollowed = %v, want %v", diag.Unfollowed, want)
	}
}

// 025 and 026 require each other; the flag must survive exactly that pair.
func TestTodoDepsToleratesCycles(t *testing.T) {
	docs := requiringPair()
	items, diag, err := designdoc.Todo(docs, todoSpecRef,
		designdoc.TodoOptions{Deps: true, Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{
		"unplanned " + todoSpecRef + "#sec-1 plan= tasks=",
		"unplanned WL-SPEC-2#sec-1 plan= tasks=",
	})
	if len(diag.Cycles) != 1 || diag.Cycles[0] != "WL-SPEC-1 -> WL-SPEC-2 -> WL-SPEC-1" {
		t.Errorf("Cycles = %v, want the spec cycle recorded", diag.Cycles)
	}
	// A requires target that is not a spec here is unfollowed even under
	// --deps, with the reason.
	if len(diag.Unfollowed) != 1 || !strings.Contains(diag.Unfollowed[0], "not a spec in this corpus") {
		t.Errorf("Unfollowed = %v, want the dangling target reported", diag.Unfollowed)
	}
}

// Repeated runs over an unchanged corpus must be byte-identical. This does
// not prove determinism on its own — that comes from the implementation
// ranging over no map — but it is what would break first if it started to.
func TestTodoOutputIsStableAcrossRuns(t *testing.T) {
	var plans []designdoc.CorpusDoc
	minted := taskSet{}
	for _, ref := range []string{"WL-PLAN-1", "WL-PLAN-2", "WL-PLAN-3", "WL-PLAN-4", "WL-PLAN-5"} {
		plans = append(plans, plan(ref, "accepted", covers(todoSpecRef+"#sec-1")))
		minted[ref] = open("task of " + ref)
	}
	docs := append(requiringPair(), plans...)
	opts := designdoc.TodoOptions{Deps: true, Tasks: planTasks(minted)}
	first, firstDiag, err := designdoc.Todo(docs, todoSpecRef, opts)
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	for i := 0; i < 20; i++ {
		got, diag, err := designdoc.Todo(docs, todoSpecRef, opts)
		if err != nil {
			t.Fatalf("Todo: %v", err)
		}
		if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", first) {
			t.Fatalf("run %d differs:\n%+v\nwant\n%+v", i, got, first)
		}
		if fmt.Sprintf("%+v", diag) != fmt.Sprintf("%+v", firstDiag) {
			t.Fatalf("run %d diagnostics differ:\n%+v\nwant\n%+v", i, diag, firstDiag)
		}
	}
}

// Without a task lookup the planning half still answers; the execution level
// degrades to "unknown" and the footer says so.
func TestTodoOffline(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1"), covers(todoSpecRef+"#sec-2")))
	items, diag, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	// Offline the plan's tasks cannot be read at all, so none are named and
	// the item says exactly that rather than "no task".
	checkItems(t, items, []string{"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks="})
	if len(diag.Notes) == 0 {
		t.Error("Notes is empty, want the offline degradation noted")
	}
	if !strings.Contains(items[0].Detail, "unknown") {
		t.Errorf("Detail = %q, want it to name the unknown execution state", items[0].Detail)
	}
}

// A plan whose acceptance minted tasks that are still `draft` is not a plan
// with no execution task (WL-616). Both are `unexecuted` — draft work is
// unclaimable, so it is not discharged — but the detail must let a reader
// tell "publish these" from "nobody ever planned this into tasks", which is
// the confusion that had whole minted plan series re-implemented.
func TestTodoDraftTasksAreMintedNotMissing(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1")),
		plan("WL-PLAN-2", "accepted", covers(todoSpecRef+"#sec-2")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{
		Tasks: planTasks(taskSet{"WL-PLAN-1": draft("WL-1", "WL-2")}),
	})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{
		"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=WL-1,WL-2",
		"unexecuted " + todoSpecRef + "#sec-2 plan=WL-PLAN-2 tasks=",
	})
	if items[0].Detail != "2 tasks minted, still draft: WL-1, WL-2" {
		t.Errorf("minted-draft Detail = %q", items[0].Detail)
	}
	if items[1].Detail != "plan minted no execution task" {
		t.Errorf("taskless plan Detail = %q", items[1].Detail)
	}
}

// A plan's open tasks are named, its closed ones are not, and a long set is
// counted rather than listed whole.
func TestTodoNamesOpenTasks(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1"), covers(todoSpecRef+"#sec-2")))
	minted := append(closed("WL-1"), open("WL-2", "WL-3", "WL-4", "WL-5")...)
	minted = append(minted, draft("WL-6")...)
	items, _, err := designdoc.Todo(docs, todoSpecRef,
		designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": minted})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{
		"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=WL-2,WL-3,WL-4,WL-5,WL-6",
	})
	if items[0].Detail != "5 tasks open: WL-2, WL-3, WL-4, +2 more (1 draft)" {
		t.Errorf("Detail = %q", items[0].Detail)
	}
}

func TestTodoRefErrors(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2), plan("WL-PLAN-1", "accepted"))
	for ref, want := range map[string]string{
		"":            "no document reference given",
		"WL-SPEC-404": "WL-SPEC-404: no such document in this corpus",
		// The walk keys on refs alone: the path a document once had names nothing.
		"docs/specs/001-example.md": "docs/specs/001-example.md: no such document in this corpus",
		"WL-PLAN-1":                 "WL-PLAN-1 is a plan; this walk starts from a spec",
	} {
		if _, _, err := designdoc.Todo(docs, ref, designdoc.TodoOptions{}); err == nil || err.Error() != want {
			t.Errorf("Todo(%q) err = %v, want %q", ref, err, want)
		}
	}
	// Callers dispatch on the sentinel, so the wrap must survive.
	_, _, err := designdoc.Todo(docs, "NO-SPEC", designdoc.TodoOptions{})
	if !errors.Is(err, designdoc.ErrNoSpec) {
		t.Errorf("Todo(\"NO-SPEC\") err = %v, want ErrNoSpec", err)
	}
}

// A fragment does not narrow the walk: it is always whole-document.
func TestTodoIgnoresRefFragment(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2))
	items, _, err := designdoc.Todo(docs, todoSpecRef+"#sec-1", designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{"unplanned " + todoSpecRef + "#sec-1,sec-2 plan= tasks="})
}

// Offline never emits `blocked`: it is a statement about another plan's task
// state, which is exactly what is unavailable (WL-REQ-186). An item's type must
// not depend on the caller's connectivity.
func TestTodoOfflineNeverBlocked(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1"), requires("WL-PLAN-2")),
		plan("WL-PLAN-2", "accepted", covers(todoSpecRef+"#sec-2")))
	online, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": open("WL-1"), "WL-PLAN-2": open("WL-2")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	if online[1].Type != "blocked" {
		t.Fatalf("online items = %v, want a blocked item", renderItems(online))
	}
	items, diag, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	// Offline names no task on either item — the tasks are the backbone's —
	// but both plans still report as unexecuted rather than as blocked.
	checkItems(t, items, []string{
		"unexecuted " + todoSpecRef + "#sec-2 plan=WL-PLAN-2 tasks=",
		"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=",
	})
	if len(diag.Notes) == 0 {
		t.Error("Notes is empty, want the degradation named")
	}
}

// Two plans requiring each other block each other forever. The walk must not
// hang, and the loop belongs in the footer: silent mutual blocking is
// indistinguishable from real ordering.
func TestTodoPlanRequiresCycle(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1"), requires("WL-PLAN-2")),
		plan("WL-PLAN-2", "accepted", covers(todoSpecRef+"#sec-2"), requires("WL-PLAN-1")))
	items, diag, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": open("WL-1"), "WL-PLAN-2": open("WL-2")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	// Both are blocked, each naming the other. Their relative order comes
	// from ranks the cycle makes arbitrary — but the walk fixes the entry
	// point, so it is the same order every run.
	checkItems(t, items, []string{
		"blocked " + todoSpecRef + "#sec-2 plan=WL-PLAN-2 tasks=WL-2",
		"blocked " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=WL-1",
	})
	if len(diag.Cycles) != 1 || !strings.Contains(diag.Cycles[0], "WL-PLAN-1 -> WL-PLAN-2 -> WL-PLAN-1") {
		t.Errorf("Cycles = %v, want the a/b plan cycle recorded once", diag.Cycles)
	}
}

// A superseded requirement is executed, so it blocks nothing — the whole point
// of reading `superseded` as discharging (WL-REQ-186).
func TestTodoSupersededRequirementDoesNotBlock(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1"), requires("WL-PLAN-2")),
		plan("WL-PLAN-2", "superseded", covers(todoSpecRef+"#sec-2")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": open("WL-1")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{
		"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=WL-1",
	})
}

// A executed requirement is done, so it blocks nothing.
func TestTodoSpentRequirementDoesNotBlock(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1"), requires("WL-PLAN-2")),
		plan("WL-PLAN-2", "executed", covers(todoSpecRef+"#sec-2")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": open("WL-1")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{
		"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=WL-1",
	})
}

// A requirement this corpus does not hold cannot be judged, and an unjudgeable
// requirement is not a blocker.
func TestTodoRequirementOutsideCorpusDoesNotBlock(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2), plan("WL-PLAN-1", "accepted",
		covers(todoSpecRef+"#sec-1"), covers(todoSpecRef+"#sec-2"), requires("WL-PLAN-404")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": open("WL-1")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{
		"unexecuted " + todoSpecRef + "#sec-1 plan=WL-PLAN-1 tasks=WL-1",
	})
}

// A spec requiring a plan is not a document this walk descends into, with or
// without --deps.
func TestTodoDepsSkipsPlanRequires(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2, requires("WL-PLAN-1")), plan("WL-PLAN-1", "accepted", covers("NO-SPEC")))
	_, diag, err := designdoc.Todo(docs, todoSpecRef,
		designdoc.TodoOptions{Deps: true, Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	if len(diag.Unfollowed) != 1 || !strings.Contains(diag.Unfollowed[0], "not a spec in this corpus") {
		t.Errorf("Unfollowed = %v, want the plan target reported unfollowed", diag.Unfollowed)
	}
}

// A plan cycle is a corpus fact, so it is reported with no closure lookup
// too — the detection must sit above the online-only blocked decision.
func TestTodoPlanRequiresCycleOffline(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1"), requires("WL-PLAN-2")),
		plan("WL-PLAN-2", "accepted", covers(todoSpecRef+"#sec-2"), requires("WL-PLAN-1")))
	items, diag, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	for _, it := range items {
		if it.Type == "blocked" {
			t.Errorf("offline items = %v, want no blocked item", renderItems(items))
			break
		}
	}
	if len(diag.Cycles) != 1 || !strings.Contains(diag.Cycles[0], "WL-PLAN-1 -> WL-PLAN-2 -> WL-PLAN-1") {
		t.Errorf("Cycles = %v, want the plan cycle recorded offline", diag.Cycles)
	}
}

// A draft plan in a requires cycle is still a cycle worth naming.
func TestTodoDraftPlanRequiresCycle(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "draft", covers(todoSpecRef+"#sec-1"), requires("WL-PLAN-2")),
		plan("WL-PLAN-2", "draft", covers(todoSpecRef+"#sec-2"), requires("WL-PLAN-1")))
	items, diag, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	if len(items) != 2 {
		t.Errorf("items = %v, want one plan-draft item each", renderItems(items))
	}
	if len(diag.Cycles) != 1 || !strings.Contains(diag.Cycles[0], "WL-PLAN-1 -> WL-PLAN-2 -> WL-PLAN-1") {
		t.Errorf("Cycles = %v, want the draft plan cycle recorded", diag.Cycles)
	}
}

// The collapsed gap's Detail reads correctly at one section: the CLI prints
// it verbatim.
func TestTodoUnplannedDetail(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2), plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": closed("WL-1")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{"unplanned " + todoSpecRef + "#sec-2 plan= tasks="})
	if items[0].Detail != "1 section has no covering plan" {
		t.Errorf("unplanned Detail = %q", items[0].Detail)
	}
}

// A draft plan beside an accepted, executed one leaves the section
// plan-draft (WL-REQ-187): the pending act is accepting it.
func TestTodoDraftBesideExecutedPlan(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2),
		plan("WL-PLAN-1", "accepted", covers(todoSpecRef+"#sec-1"), covers(todoSpecRef+"#sec-2")),
		plan("WL-PLAN-2", "draft", covers(todoSpecRef+"#sec-1")))
	items, _, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(taskSet{"WL-PLAN-1": closed("WL-1")})})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	checkItems(t, items, []string{
		"plan-draft " + todoSpecRef + "#sec-1 plan=WL-PLAN-2 tasks=",
	})
}

// One requires target written twice is one unfollowed edge, not two.
func TestTodoUnfollowedIsDeduplicated(t *testing.T) {
	docs := corpus(spec(todoSpecRef, "accepted", 2, requires("WL-SPEC-2"), requires("WL-SPEC-2")), spec("WL-SPEC-2", "accepted", 1))
	_, diag, err := designdoc.Todo(docs, todoSpecRef, designdoc.TodoOptions{Tasks: planTasks(nil)})
	if err != nil {
		t.Fatalf("Todo: %v", err)
	}
	if len(diag.Unfollowed) != 1 {
		t.Errorf("Unfollowed = %v, want the repeated edge listed once", diag.Unfollowed)
	}
}
