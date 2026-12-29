package designdoc

import (
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// mustParsePlan parses a plan body with a minimal H1 title prepended, the
// shape every real plan document has.
func mustParsePlan(t *testing.T, body string) *Document {
	t.Helper()
	src := "# Plan title\n\n" + body
	d, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return d
}

func TestPlanTasksThreeDefinitions(t *testing.T) {
	d := mustParsePlan(t, `## Tasks

### Task 1 — First task

`+"```yaml"+`
kind: feature
priority: high
skills:
  - superpowers:test-driven-development
blockedBy: [ ]
`+"```"+`

Do the first thing.

- [ ] step one

### Task 2 — Second task

`+"```yaml"+`
kind: bug
priority: low
blockedBy: [1]
`+"```"+`

Do the second thing.

### Task 3 — Third task

`+"```yaml"+`
kind: chore
`+"```"+`

Do the third thing.
`)

	defs, err := PlanTasks(d)
	if err != nil {
		t.Fatalf("PlanTasks: %v", err)
	}
	if len(defs) != 3 {
		t.Fatalf("got %d defs, want 3", len(defs))
	}

	if defs[0].Title != "First task" || defs[1].Title != "Second task" || defs[2].Title != "Third task" {
		t.Errorf("titles = %q, %q, %q", defs[0].Title, defs[1].Title, defs[2].Title)
	}
	if defs[0].Kind != "feature" || defs[0].Priority != "high" {
		t.Errorf("def 1 kind/priority = %q/%q, want feature/high", defs[0].Kind, defs[0].Priority)
	}
	if !reflect.DeepEqual(defs[0].Skills, []string{"superpowers:test-driven-development"}) {
		t.Errorf("def 1 skills = %v", defs[0].Skills)
	}
	if len(defs[0].BuildDependsOn) != 0 {
		t.Errorf("def 1 blockedBy = %v, want empty", defs[0].BuildDependsOn)
	}
	if !strings.Contains(defs[0].Body, "Do the first thing.") || !strings.Contains(defs[0].Body, "- [ ] step one") {
		t.Errorf("def 1 body = %q, missing prose/steps", defs[0].Body)
	}
	if strings.Contains(defs[0].Body, "kind: feature") {
		t.Errorf("def 1 body still contains the yaml fence: %q", defs[0].Body)
	}

	if defs[1].Kind != "bug" || defs[1].Priority != "low" {
		t.Errorf("def 2 kind/priority = %q/%q, want bug/low", defs[1].Kind, defs[1].Priority)
	}
	if !reflect.DeepEqual(defs[1].BuildDependsOn, []int{1}) {
		t.Errorf("def 2 blockedBy = %v, want [1]", defs[1].BuildDependsOn)
	}

	// Fence carrying only kind: defaults apply.
	if defs[2].Kind != "chore" {
		t.Errorf("def 3 kind = %q, want chore", defs[2].Kind)
	}
	if defs[2].Priority != "medium" {
		t.Errorf("def 3 priority = %q, want default medium", defs[2].Priority)
	}
	if len(defs[2].Skills) != 0 {
		t.Errorf("def 3 skills = %v, want none", defs[2].Skills)
	}
	if len(defs[2].BuildDependsOn) != 0 {
		t.Errorf("def 3 blockedBy = %v, want none", defs[2].BuildDependsOn)
	}
}

func TestPlanTasksMissingOrKindlessFence(t *testing.T) {
	tests := map[string]string{
		"no fence at all": `## Tasks

### Task 1 — Only task

Just prose, no yaml fence.
`,
		"fence without kind": `## Tasks

### Task 1 — Only task

` + "```yaml" + `
priority: high
` + "```" + `

Prose.
`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			d := mustParsePlan(t, body)
			_, err := PlanTasks(d)
			if err == nil {
				t.Fatal("PlanTasks: want error, got nil")
			}
			if !strings.Contains(err.Error(), "kind is required") {
				t.Errorf("error = %q, want it to mention kind is required", err)
			}
			if !strings.Contains(err.Error(), "1") {
				t.Errorf("error = %q, want it to name task 1", err)
			}
		})
	}
}

// TestPlanTasksAliasesDeprecatedKind proves a pre-025 plan body using the
// retired "spec" spelling still mints, as "design" (WL-138).
func TestPlanTasksAliasesDeprecatedKind(t *testing.T) {
	d := mustParsePlan(t, `## Tasks

### Task 1 — Only task

`+"```yaml"+`
kind: spec
`+"```"+`

Prose.
`)
	defs, err := PlanTasks(d)
	if err != nil {
		t.Fatalf("PlanTasks: %v", err)
	}
	if defs[0].Kind != "design" {
		t.Errorf("kind = %q, want design", defs[0].Kind)
	}
}

func TestPlanTasksBlockedByBasic(t *testing.T) {
	d := mustParsePlan(t, `## Tasks

### Task 1 — First

`+"```yaml"+`
kind: feature
`+"```"+`

First.

### Task 2 — Second

`+"```yaml"+`
kind: feature
blockedBy: [1]
`+"```"+`

Second.
`)
	defs, err := PlanTasks(d)
	if err != nil {
		t.Fatalf("PlanTasks: %v", err)
	}
	if !reflect.DeepEqual(defs[1].BuildDependsOn, []int{1}) {
		t.Errorf("def 2 blockedBy = %v, want [1]", defs[1].BuildDependsOn)
	}
}

func TestPlanTasksBlockedByDanglingOrSelf(t *testing.T) {
	tests := map[string]string{
		"names a number not in the file": `## Tasks

### Task 1 — First

` + "```yaml" + `
kind: feature
blockedBy: [5]
` + "```" + `

First.
`,
		"names its own number": `## Tasks

### Task 1 — First

` + "```yaml" + `
kind: feature
blockedBy: [1]
` + "```" + `

First.
`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			d := mustParsePlan(t, body)
			_, err := PlanTasks(d)
			if err == nil {
				t.Fatal("PlanTasks: want error, got nil")
			}
			if !strings.Contains(err.Error(), "1") {
				t.Errorf("error = %q, want it to name task 1", err)
			}
			if !strings.Contains(err.Error(), "buildDependsOn") {
				t.Errorf("error = %q, want it to name the dependency key", err)
			}
		})
	}
}

func TestPlanTasksBlockedByCycle(t *testing.T) {
	d := mustParsePlan(t, `## Tasks

### Task 1 — First

`+"```yaml"+`
kind: feature
blockedBy: [2]
`+"```"+`

First.

### Task 2 — Second

`+"```yaml"+`
kind: feature
blockedBy: [1]
`+"```"+`

Second.
`)
	_, err := PlanTasks(d)
	if err == nil {
		t.Fatal("PlanTasks: want error, got nil")
	}
	if !strings.Contains(err.Error(), "cycle") {
		t.Errorf("error = %q, want it to mention a cycle", err)
	}
	if !strings.Contains(err.Error(), "1") || !strings.Contains(err.Error(), "2") {
		t.Errorf("error = %q, want it to name tasks 1 and 2", err)
	}
}

func TestPlanTasksUnmintableOrUnknownKind(t *testing.T) {
	tests := map[string]string{
		"review":   "review",
		"spike":    "spike",
		"nonsense": "epic",
	}
	for name, kind := range tests {
		t.Run(name, func(t *testing.T) {
			d := mustParsePlan(t, `## Tasks

### Task 1 — Only task

`+"```yaml"+`
kind: `+kind+`
`+"```"+`

Prose.
`)
			_, err := PlanTasks(d)
			if err == nil {
				t.Fatal("PlanTasks: want error, got nil")
			}
			if !strings.Contains(err.Error(), "1") {
				t.Errorf("error = %q, want it to name task 1", err)
			}
			if !strings.Contains(err.Error(), kind) {
				t.Errorf("error = %q, want it to name the value %q", err, kind)
			}
		})
	}
}

func TestPlanTasksUnmintablePriority(t *testing.T) {
	d := mustParsePlan(t, `## Tasks

### Task 1 — Only task

`+"```yaml"+`
kind: feature
priority: urgent
`+"```"+`

Prose.
`)
	_, err := PlanTasks(d)
	if err == nil {
		t.Fatal("PlanTasks: want error, got nil")
	}
	if !strings.Contains(err.Error(), "priority") || !strings.Contains(err.Error(), "urgent") {
		t.Errorf("error = %q, want it to name the bad priority", err)
	}
}

func TestPlanTasksNumberingErrors(t *testing.T) {
	fence := "```yaml\nkind: feature\n```\n\nProse.\n"
	tests := map[string]string{
		"gap": `## Tasks

### Task 1 — First

` + fence + `
### Task 3 — Third

` + fence,
		"out of order": `## Tasks

### Task 2 — Second

` + fence + `
### Task 1 — First

` + fence,
		"duplicate": `## Tasks

### Task 1 — First

` + fence + `
### Task 1 — First again

` + fence,
		"starts at 2": `## Tasks

### Task 2 — Only task

` + fence,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			d := mustParsePlan(t, body)
			_, err := PlanTasks(d)
			if err == nil {
				t.Fatal("PlanTasks: want error, got nil")
			}
			if !strings.Contains(err.Error(), "without gaps") {
				t.Errorf("error = %q, want it to mention the numbering rule", err)
			}
		})
	}
}

func TestPlanTasksHeadingNearMisses(t *testing.T) {
	fence := "```yaml\nkind: feature\n```\n\nProse.\n"
	tests := map[string]string{
		"hyphen instead of em dash":  "### Task 1 - Title\n\n" + fence,
		"en dash instead of em dash": "### Task 1 – Title\n\n" + fence,
		"empty title":                "### Task 1 — \n\n" + fence,
	}
	for name, heading := range tests {
		t.Run(name, func(t *testing.T) {
			d := mustParsePlan(t, "## Tasks\n\n"+heading)
			_, err := PlanTasks(d)
			if err == nil {
				t.Fatal("PlanTasks: want error, got nil")
			}
			if !strings.Contains(err.Error(), "Task <N>") {
				t.Errorf("error = %q, want it to quote the expected heading shape", err)
			}
		})
	}
}

func TestPlanTasksStrayContentBeforeFirstHeading(t *testing.T) {
	d := mustParsePlan(t, `## Tasks

This paragraph should not be here.

### Task 1 — Only task

`+"```yaml"+`
kind: feature
`+"```"+`

Prose.
`)
	_, err := PlanTasks(d)
	if err == nil {
		t.Fatal("PlanTasks: want error, got nil")
	}
	if !strings.Contains(err.Error(), "non-blank content") {
		t.Errorf("error = %q, want it to mention stray content", err)
	}
}

func TestPlanTasksTwoTasksSections(t *testing.T) {
	d := mustParsePlan(t, `## Tasks

### Task 1 — Only task

`+"```yaml"+`
kind: feature
`+"```"+`

Prose.

## Tasks

### Task 1 — Duplicate section's task

`+"```yaml"+`
kind: feature
`+"```"+`

Prose.
`)
	_, err := PlanTasks(d)
	if err == nil {
		t.Fatal("PlanTasks: want error, got nil")
	}
	if !strings.Contains(err.Error(), "exactly one") {
		t.Errorf("error = %q, want it to say exactly one \"## Tasks\" section", err)
	}
}

func TestPlanTasksHeadingsOutsideTasksSectionAreIgnored(t *testing.T) {
	d := mustParsePlan(t, `## Background

### Task 1 — Not a real task definition

This lives outside ## Tasks and must be ignored.

## Tasks

### Task 1 — Real task

`+"```yaml"+`
kind: feature
`+"```"+`

Prose.
`)
	defs, err := PlanTasks(d)
	if err != nil {
		t.Fatalf("PlanTasks: %v", err)
	}
	if len(defs) != 1 {
		t.Fatalf("got %d defs, want 1", len(defs))
	}
	if defs[0].Title != "Real task" {
		t.Errorf("title = %q, want %q", defs[0].Title, "Real task")
	}
}

func TestPlanTasksNoTasksSectionOrNoHeadings(t *testing.T) {
	tests := map[string]string{
		"no ## Tasks section at all": `## Background

Just some prose.
`,
		"## Tasks section with no task headings": `## Tasks

## Background

Nothing here.
`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			d := mustParsePlan(t, body)
			_, err := PlanTasks(d)
			if err == nil {
				t.Fatal("PlanTasks: want error, got nil")
			}
			if !strings.Contains(err.Error(), "plan defines no tasks") {
				t.Errorf("error = %q, want \"plan defines no tasks\"", err)
			}
		})
	}
}

// TestPlanMintableKindsMatchLiveKindSet guards the invariant WL-REQ-172 wants:
// the plan-mintable kind subset cannot silently drift from the live kind set.
// ns.TaskKinds is that set — generated from ns/concept.ttl's wlc:TaskKind
// scheme, which the tasks.kind CHECK constraint and internal/api's validKinds
// also mirror (TestTaskKindsAgreeAcrossSources holds those together). A plan
// may mint every kind except the three that are not plannable units of the
// plan's own work: review and spike, plus rally, which is hand-assembled
// rather than minted.
func TestPlanMintableKindsMatchLiveKindSet(t *testing.T) {
	want := make([]string, 0, len(ns.TaskKinds))
	for _, k := range ns.TaskKinds {
		if k == "review" || k == "spike" || k == "rally" {
			continue
		}
		want = append(want, k)
	}
	sort.Strings(want)

	got := make([]string, len(planMintableKinds()))
	copy(got, planMintableKinds())
	sort.Strings(got)

	if !reflect.DeepEqual(got, want) {
		t.Errorf("planMintableKinds = %v, want %v", got, want)
	}
}

// TestPlanTasksDuplicateTitles: a title is a declaration's identity across a
// re-accept (WL-REQ-172), so two declarations spelled the same way are refused
// at the parse rather than resolved by a coin flip at the mint.
func TestPlanTasksDuplicateTitles(t *testing.T) {
	d := mustParsePlan(t, `## Tasks

### Task 1 — Same title

`+"```yaml"+`
kind: feature
`+"```"+`

First.

### Task 2 — Same title

`+"```yaml"+`
kind: chore
`+"```"+`

Second.
`)
	_, err := PlanTasks(d)
	if err == nil {
		t.Fatal("PlanTasks: want error, got nil")
	}
	if !strings.Contains(err.Error(), "Same title") {
		t.Errorf("error = %q, want it to name the shared title", err)
	}
	for _, n := range []string{"1", "2"} {
		if !strings.Contains(err.Error(), n) {
			t.Errorf("error = %q, want it to name task %s", err, n)
		}
	}
}

// TestIsCoverageOnlyPlan: a plan that records coverage for work already built
// has no "## Tasks" section to mint from, and accepting it is the only way its
// claims count (WL-REQ-186). The near misses — an empty "## Tasks" heading, and a
// plan claiming nothing at all — stay PlanTasks' error.
func TestIsCoverageOnlyPlan(t *testing.T) {
	const coversFront = `---
status: draft
covers:
  - docs/specs/004-execution-backbone.md#sec-6.3
---
`
	const defersFront = `---
status: draft
defers:
  - spec: docs/specs/025-documents-in-the-backbone.md#sec-12
    to: docs/specs/006-knowledge-graph.md
---
`
	const bareFront = "---\nstatus: draft\n---\n"

	tests := map[string]struct {
		front, body string
		want        bool
	}{
		"covers, no Tasks section": {coversFront, "## Background\n\nProse.\n", true},
		"defers, no Tasks section": {defersFront, "## Background\n\nProse.\n", true},
		"no claims, no Tasks":      {bareFront, "## Background\n\nProse.\n", false},
		"no frontmatter":           {"", "## Background\n\nProse.\n", false},
		"covers, empty Tasks":      {coversFront, "## Tasks\n\n## Background\n\nProse.\n", false},
		"covers, declared Tasks": {coversFront, "## Tasks\n\n### Task 1 — Do the thing\n\n" +
			"```yaml\nkind: chore\n```\n", false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			d, err := Parse([]byte(tc.front + "\n# Plan title\n\n" + tc.body))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if got := IsCoverageOnlyPlan(d); got != tc.want {
				t.Errorf("IsCoverageOnlyPlan = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestAnnotatePlanTaskHeadings: the id lands at the end of the title, inside
// the heading and before any anchor, and only on a real task heading.
func TestAnnotatePlanTaskHeadings(t *testing.T) {
	body := "# Plan\n\n" +
		"## Tasks\n\n" +
		"### Task 1 — Extract the hot paths\n\n" +
		"### Task 2 — Migrate the bindings {#sec-2}\n\n" +
		"### Task 3 — Not yet minted\n\n" +
		"```\n### Task 1 — Extract the hot paths\n```\n" +
		"Prose naming Task 1 — Extract the hot paths stays prose.\n"
	ids := map[string]string{
		"Extract the hot paths": "WL-312",
		"Migrate the bindings":  "WL-313",
		"Withdrawn declaration": "WL-999",
	}
	want := "# Plan\n\n" +
		"## Tasks\n\n" +
		"### Task 1 — Extract the hot paths (WL-312)\n\n" +
		"### Task 2 — Migrate the bindings (WL-313) {#sec-2}\n\n" +
		"### Task 3 — Not yet minted\n\n" +
		"```\n### Task 1 — Extract the hot paths\n```\n" +
		"Prose naming Task 1 — Extract the hot paths stays prose.\n"
	if got := AnnotatePlanTaskHeadings(body, ids); got != want {
		t.Errorf("AnnotatePlanTaskHeadings:\ngot:\n%s\nwant:\n%s", got, want)
	}

	// An annotated heading still parses as the declaration it names, so the
	// annotation cannot be mistaken for a title edit if it ever round-trips.
	if got := AnnotatePlanTaskHeadings(body, nil); got != body {
		t.Errorf("no ids: body changed")
	}
}

// TestAnnotatedHeadingKeepsPlanTasksParse: the annotated body is still a plan
// PlanTasks accepts — the annotation only appends to the title.
func TestAnnotatedHeadingKeepsPlanTasksParse(t *testing.T) {
	body := "# Plan\n\n## Tasks\n\n### Task 1 — Do the thing\n\n```yaml\nkind: chore\n```\n\nBody.\n"
	annotated := AnnotatePlanTaskHeadings(body, map[string]string{"Do the thing": "WL-7"})
	d, err := Parse([]byte(annotated))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	tasks, err := PlanTasks(d)
	if err != nil {
		t.Fatalf("PlanTasks: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Title != "Do the thing (WL-7)" {
		t.Fatalf("got %+v", tasks)
	}
}

func TestPlanTasksUsesKindPolicy(t *testing.T) {
	original := ns.TaskKindDescriptors["review"]
	policy := original
	policy.PlanMintable = true
	ns.TaskKindDescriptors["review"] = policy
	defer func() { ns.TaskKindDescriptors["review"] = original }()
	d := mustParsePlan(t, "## Tasks\n\n### Task 1 — Review\n\n```yaml\nkind: review\n```\n")
	if _, err := PlanTasks(d); err != nil {
		t.Fatalf("configured plan-mintable kind: %v", err)
	}
}

// planTaskSection is one minimal task section for the fence tests.
func planTaskSection(n int, title, body string) string {
	return "### Task " + strconv.Itoa(n) + " — " + title + "\n\n```yaml\nkind: chore\n```\n\n" + body + "\n\n"
}

// A line opening with backticks whose info string holds a backtick is an
// inline code span, not a fence, so the tasks after it still parse
// (WL-PLAN-166).
func TestPlanTasksBacktickLineThatIsNotAFence(t *testing.T) {
	body := "## Tasks\n\n" +
		planTaskSection(1, "First", "```` ```{mermaid} ```` blocks render as diagrams in the cockpit.") +
		planTaskSection(2, "Second", "Body two.") +
		planTaskSection(3, "Third", "Body three.")
	d := mustParsePlan(t, body)
	defs, err := PlanTasks(d)
	if err != nil {
		t.Fatalf("PlanTasks: %v", err)
	}
	if len(defs) != 3 {
		t.Fatalf("got %d defs, want 3", len(defs))
	}
	if got := AnnotatePlanTaskHeadings(body, map[string]string{"Third": "WL-9"}); !strings.Contains(got, "Third (WL-9)") {
		t.Errorf("AnnotatePlanTaskHeadings missed the heading after the backtick line:\n%s", got)
	}
}

// A three-backtick line inside a four-backtick fence does not close it.
func TestPlanTasksLongerFenceHoldsShorterOne(t *testing.T) {
	d := mustParsePlan(t, "## Tasks\n\n"+
		planTaskSection(1, "First", "````markdown\n```\n### Task 9 — Not a task\n```\n````")+
		planTaskSection(2, "Second", "Body two."))
	defs, err := PlanTasks(d)
	if err != nil {
		t.Fatalf("PlanTasks: %v", err)
	}
	if len(defs) != 2 || defs[1].Title != "Second" {
		t.Fatalf("got %+v, want tasks First and Second", defs)
	}
	if !strings.Contains(defs[0].Body, "### Task 9 — Not a task") {
		t.Errorf("task 1 body lost its fenced content: %q", defs[0].Body)
	}
}

// A task heading swallowed by an unclosed fence is reported, so a truncated
// parse is never silent.
func TestUncountedTaskHeadings(t *testing.T) {
	d := mustParsePlan(t, "## Tasks\n\n"+
		planTaskSection(1, "First", "```\nnever closed")+
		planTaskSection(2, "Second", "Body two."))
	got := UncountedTaskHeadings(d)
	if len(got) != 1 || !strings.Contains(got[0], "### Task 2 — Second") {
		t.Errorf("UncountedTaskHeadings = %q, want one finding naming Task 2", got)
	}

	clean := mustParsePlan(t, "## Tasks\n\n"+planTaskSection(1, "First", "Body."))
	if got := UncountedTaskHeadings(clean); len(got) != 0 {
		t.Errorf("clean plan: UncountedTaskHeadings = %q, want none", got)
	}
}

// depPlan is a three-task plan whose third task carries the given fence lines.
func depPlan(t *testing.T, first, third string) *Document {
	t.Helper()
	fence := func(n, extra string) string {
		return "\n### Task " + n + " — T" + n + "\n\n```yaml\nkind: feature\n" + extra + "```\n"
	}
	return mustParsePlan(t, "## Tasks\n"+fence("1", first)+fence("2", "")+fence("3", third))
}

// The dependency keys of WL-REQ-1901; blockedBy is read as buildDependsOn.
func TestPlanTasksDependencyKeys(t *testing.T) {
	for _, tc := range []struct {
		fence               string
		spec, build, deploy []int
	}{
		{"specDependsOn: [1]\n", []int{1}, nil, nil},
		{"buildDependsOn: [1]\n", nil, []int{1}, nil},
		{"specDependsOn: [1]\nbuildDependsOn: [2]\n", []int{1}, []int{2}, nil},
		{"blockedBy: [2]\n", nil, []int{2}, nil},
		{"deployDependsOn: [1, 2]\n", nil, nil, []int{1, 2}},
		{"buildDependsOn: [1]\ndeployDependsOn: [1]\n", nil, []int{1}, []int{1}},
	} {
		defs, err := PlanTasks(depPlan(t, "", tc.fence))
		if err != nil {
			t.Fatalf("%q: %v", tc.fence, err)
		}
		if got := defs[2]; !reflect.DeepEqual(got.SpecDependsOn, tc.spec) || !reflect.DeepEqual(got.BuildDependsOn, tc.build) || !reflect.DeepEqual(got.DeployDependsOn, tc.deploy) {
			t.Errorf("%q: spec %v build %v deploy %v, want %v %v %v", tc.fence, got.SpecDependsOn, got.BuildDependsOn, got.DeployDependsOn, tc.spec, tc.build, tc.deploy)
		}
	}
}

func TestPlanTasksDependencyKeyErrors(t *testing.T) {
	for _, tc := range []struct{ first, third, want string }{
		{"", "blockedBy: [1]\nspecDependsOn: [2]\n", "task 3: blockedBy cannot be combined"},
		{"", "blockedBy: [1]\nbuildDependsOn: []\n", "task 3: blockedBy cannot be combined"},
		{"", "specDependsOn: [1]\nbuildDependsOn: [1]\n", "task 3: task 1 is in both"},
		{"", "specDependsOn: [1, 1]\n", "task 3: specDependsOn names task 1 twice"},
		{"", "buildDependsOn: [2, 1, 2]\n", "task 3: buildDependsOn names task 2 twice"},
		{"", "specDependsOn: [3]\n", "task 3: specDependsOn names itself"},
		{"", "buildDependsOn: [9]\n", "task 3: buildDependsOn names task 9"},
		{"specDependsOn: [3]\n", "buildDependsOn: [1]\n", "dependency cycle"},
		{"", "blockedBy: [1]\ndeployDependsOn: [2]\n", "task 3: blockedBy cannot be combined"},
		{"", "deployDependsOn: [1, 1]\n", "task 3: deployDependsOn names task 1 twice"},
		{"", "deployDependsOn: [3]\n", "task 3: deployDependsOn names itself"},
		{"", "deployDependsOn: [9]\n", "task 3: deployDependsOn names task 9"},
		{"deployDependsOn: [3]\n", "buildDependsOn: [1]\n", "dependency cycle"},
		{"specDependsOn: [3]\n", "deployDependsOn: [1]\n", "dependency cycle"},
	} {
		_, err := PlanTasks(depPlan(t, tc.first, tc.third))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q/%q: err = %v, want %q", tc.first, tc.third, err, tc.want)
		}
	}
}
