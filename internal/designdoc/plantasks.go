package designdoc

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sunstoneinstitute/worklode/internal/mdfence"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// PlanTask is one task definition in a plan document's ## Tasks section —
// the plan task format WL-REQ-172 mints from (docs/authoring-design-docs.md
// carries the canonical definition).
type PlanTask struct {
	Number   int
	Title    string   // heading text after "Task N — "
	Body     string   // the section's own content, yaml fence excluded
	Kind     string   // required; one of the plan-mintable kinds (WL-REQ-173)
	Priority string   // default "medium"
	Skills   []string // plugin:skill ids the executing agent loads

	// Task numbers within this plan, by dependency kind (WL-REQ-1901).
	SpecDependsOn   []int
	BuildDependsOn  []int
	DeployDependsOn []int
}

// PlanDependency is one dependency key of a declaration and the task numbers it
// lists. The key is also the edge type it mints.
type PlanDependency struct {
	Kind  string
	Tasks []int
}

// Dependencies returns the declaration's three dependency keys (WL-REQ-173).
func (t PlanTask) Dependencies() []PlanDependency {
	return []PlanDependency{
		{"specDependsOn", t.SpecDependsOn},
		{"buildDependsOn", t.BuildDependsOn},
		{"deployDependsOn", t.DeployDependsOn},
	}
}

// planTaskHeadingRE matches a task subsection heading's Title (the heading
// text with hashes, number and anchor already stripped by Parse): "Task 1 —
// Short imperative title". The em dash is part of the format (WL-REQ-172);
// hyphens and en dashes are near misses, not accepted alternatives.
var planTaskHeadingRE = regexp.MustCompile(`^Task\s+(\d+)\s+—\s+(.+)$`)

// planMintableKinds follows the generated task-kind policy.
func planMintableKinds() []string {
	return ns.TaskKindsMatching(func(d ns.TaskKindDescriptor) bool { return d.PlanMintable })
}

// planPriorities is the priority values a task definition may declare
// (docs/authoring-design-docs.md's key table); "medium" is the default when
// the key is absent. A plan may declare any live priority, so this is the
// live set rather than a copy of it.
var planPriorities = model.TaskPriorities

// planTaskFence is the yaml metadata block a task subsection opens with.
// KnownFields makes a typoed key an error rather than a silent drop,
// matching parseFrontmatter's stance.
type planTaskFence struct {
	Kind            string   `yaml:"kind"`
	Priority        string   `yaml:"priority"`
	Skills          []string `yaml:"skills"`
	SpecDependsOn   []int    `yaml:"specDependsOn"`
	BuildDependsOn  []int    `yaml:"buildDependsOn"`
	DeployDependsOn []int    `yaml:"deployDependsOn"`
	BlockedBy       []int    `yaml:"blockedBy"` // read as buildDependsOn until WL-1555
}

// PlanTasks extracts the task definitions the accept transaction mints:
// the `### Task N — Title` sections under the single `## Tasks` heading,
// each opening with a yaml metadata fence (kind required; priority, skills,
// specDependsOn, buildDependsOn, deployDependsOn optional). Validation errors name the task; the
// numbers run 1, 2, 3… in document order without gaps, and the dependencies of
// all three kinds together must be acyclic (WL-REQ-172).
func PlanTasks(d *Document) ([]PlanTask, error) {
	var sections []*Section
	for _, sec := range d.Sections {
		if sec.Level == 2 && strings.TrimSpace(sec.Title) == "Tasks" {
			sections = append(sections, sec)
		}
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("plan defines no tasks: no \"## Tasks\" section")
	}
	if len(sections) > 1 {
		return nil, fmt.Errorf("plan has %d \"## Tasks\" sections, want exactly one", len(sections))
	}
	tasksSec := sections[0]

	if strings.TrimSpace(tasksSec.Body) != "" {
		return nil, fmt.Errorf(
			"\"## Tasks\": non-blank content before the first task heading (WL-REQ-173 allows only task subsections): %q",
			strings.TrimSpace(tasksSec.Body))
	}
	if len(tasksSec.Children) == 0 {
		return nil, fmt.Errorf("plan defines no tasks: \"## Tasks\" section has no task headings")
	}

	defs := make([]PlanTask, 0, len(tasksSec.Children))
	for _, child := range tasksSec.Children {
		def, err := parsePlanTask(child)
		if err != nil {
			return nil, err
		}
		defs = append(defs, def)
	}

	if err := checkPlanTaskNumbering(defs); err != nil {
		return nil, err
	}
	if err := checkPlanTaskTitles(defs); err != nil {
		return nil, err
	}
	if err := checkPlanTaskDependencies(defs); err != nil {
		return nil, err
	}

	return defs, nil
}

// parsePlanTask parses one `### Task N — Title` subsection: the heading
// shape, its yaml fence, and the fence's fields.
func parsePlanTask(sec *Section) (PlanTask, error) {
	heading := strings.TrimRight(sec.headingSource(), "\r\n")
	// A heading that does not match, and one whose title is only whitespace,
	// are the same defect and report the same way.
	badShape := func() error {
		return fmt.Errorf("task heading %q: want \"Task <N> — <title>\" (em dash)", heading)
	}
	m := planTaskHeadingRE.FindStringSubmatch(strings.TrimSpace(sec.Title))
	if m == nil {
		return PlanTask{}, badShape()
	}
	number, err := strconv.Atoi(m[1])
	if err != nil {
		return PlanTask{}, fmt.Errorf("task heading %q: invalid task number: %w", heading, err)
	}
	title := strings.TrimSpace(m[2])
	if title == "" {
		return PlanTask{}, badShape()
	}

	fenceSrc, body, found := splitPlanTaskFence(sec.Body)
	var meta planTaskFence
	if found && strings.TrimSpace(fenceSrc) != "" {
		dec := yaml.NewDecoder(strings.NewReader(fenceSrc))
		dec.KnownFields(true)
		if err := dec.Decode(&meta); err != nil {
			return PlanTask{}, fmt.Errorf("task %d: yaml fence: %w", number, err)
		}
	}

	if meta.Kind == "" {
		return PlanTask{}, fmt.Errorf("task %d: kind is required", number)
	}
	// Normalise without counting an alias use: a plan body is stored input,
	// discoverable by querying the documents themselves, unlike a request
	// (see kindAliasUses in internal/api/server.go).
	meta.Kind, _ = ns.NormalizeTaskKind(meta.Kind)
	if policy, ok := ns.TaskKindDescriptors[meta.Kind]; !ok || !policy.PlanMintable {
		return PlanTask{}, fmt.Errorf(
			"task %d: kind %q is not plan-mintable; want one of %s",
			number, meta.Kind, strings.Join(planMintableKinds(), ", "))
	}

	priority := meta.Priority
	if priority == "" {
		priority = "medium"
	}
	if !slices.Contains(planPriorities, priority) {
		return PlanTask{}, fmt.Errorf(
			"task %d: priority %q invalid; want one of %s",
			number, priority, strings.Join(planPriorities, ", "))
	}

	if meta.BlockedBy != nil {
		if meta.SpecDependsOn != nil || meta.BuildDependsOn != nil || meta.DeployDependsOn != nil {
			return PlanTask{}, fmt.Errorf(
				"task %d: blockedBy cannot be combined with specDependsOn, buildDependsOn or deployDependsOn; write it as buildDependsOn (WL-REQ-1901)", number)
		}
		meta.BuildDependsOn = meta.BlockedBy
	}
	// A closed task satisfies both keys, so naming one twice says nothing more.
	// deployDependsOn may repeat either: it waits for a deploy, which neither does.
	for _, n := range meta.SpecDependsOn {
		if slices.Contains(meta.BuildDependsOn, n) {
			return PlanTask{}, fmt.Errorf(
				"task %d: task %d is in both specDependsOn and buildDependsOn", number, n)
		}
	}

	return PlanTask{
		Number:   number,
		Title:    title,
		Body:     body,
		Kind:     meta.Kind,
		Priority: priority,
		Skills:   meta.Skills,

		SpecDependsOn:   meta.SpecDependsOn,
		BuildDependsOn:  meta.BuildDependsOn,
		DeployDependsOn: meta.DeployDependsOn,
	}, nil
}

// splitPlanTaskFence finds the yaml metadata fence a task section must open
// with (blank lines aside) and returns its content plus the section body
// with the fence removed. found is false when the section does not open
// with a ```yaml/~~~yaml fence — a fence appearing later in the body is
// ordinary body content, not metadata.
func splitPlanTaskFence(body string) (fenceContent, rest string, found bool) {
	lines := splitLines(body)
	// TrimSpace already drops the \r a CRLF line carries.
	lineText := func(i int) string { return strings.TrimSpace(lines[i].text(body)) }

	i := 0
	for i < len(lines) && lineText(i) == "" {
		i++
	}
	if i >= len(lines) {
		return "", body, false
	}

	mark, info := mdfence.Open(lineText(i))
	if mark == "" || info != "yaml" {
		return "", body, false
	}

	j := i + 1
	for j < len(lines) {
		if mdfence.Closes(lineText(j), mark) {
			break
		}
		j++
	}
	if j >= len(lines) {
		// Unterminated fence: not a recognisable metadata block.
		return "", body, false
	}

	fenceContent = body[lines[i+1].start:lines[j].start]
	rest = body[:lines[i].start] + body[lines[j].end:]
	return fenceContent, rest, true
}

// fencedTaskHeadingRE matches a line shaped like a task heading.
var fencedTaskHeadingRE = regexp.MustCompile(`(?m)^###[ \t]+Task[ \t]+\d.*$`)

// UncountedTaskHeadings reports every "### Task N" line under "## Tasks" that
// the parse read as fenced code rather than a heading, the trace an unclosed
// fence leaves when it swallows the tasks after it.
func UncountedTaskHeadings(d *Document) []string {
	var out []string
	in := false
	for _, sec := range d.Sections {
		if sec.Level <= 2 {
			in = sec.Level == 2 && strings.TrimSpace(sec.Title) == "Tasks"
		}
		if !in {
			continue
		}
		for _, h := range fencedTaskHeadingRE.FindAllString(sec.Body, -1) {
			out = append(out, fmt.Sprintf(
				"%q under \"## Tasks\" is inside a fenced code block, so it is not a task; check for an unclosed fence above it",
				strings.TrimRight(h, "\r")))
		}
	}
	return out
}

// checkPlanTaskNumbering enforces that N runs 1, 2, 3… in document order
// without gaps (WL-REQ-173).
func checkPlanTaskNumbering(defs []PlanTask) error {
	for i, def := range defs {
		if def.Number != i+1 {
			return fmt.Errorf(
				"task numbers must run 1, 2, 3… in document order without gaps: "+
					"task %q is number %d, want %d", def.Title, def.Number, i+1)
		}
	}
	return nil
}

// checkPlanTaskTitles enforces that no two declarations in one plan share a
// title. The title is a declaration's identity across a re-accept (WL-REQ-172):
// it is what the minted task records, and what says whether a declaration
// already has a row. Two declarations spelled the same way would have one
// identity between them, so the ambiguity is refused at the parse rather than
// resolved by a coin flip at the mint.
func checkPlanTaskTitles(defs []PlanTask) error {
	seen := make(map[string]int, len(defs))
	for _, def := range defs {
		if first, dup := seen[def.Title]; dup {
			return fmt.Errorf(
				"tasks %d and %d share the title %q: a title is a task declaration's identity across a re-accept (WL-REQ-173)",
				first, def.Number, def.Title)
		}
		seen[def.Title] = def.Number
	}
	return nil
}

// checkPlanTaskDependencies validates that every entry of the three dependency
// keys names another task this plan defines, not itself, and that the three
// together are acyclic.
func checkPlanTaskDependencies(defs []PlanTask) error {
	n := len(defs)
	for _, def := range defs {
		for _, dep := range def.Dependencies() {
			for i, b := range dep.Tasks {
				if slices.Contains(dep.Tasks[:i], b) {
					return fmt.Errorf("task %d: %s names task %d twice", def.Number, dep.Kind, b)
				}
				if b == def.Number {
					return fmt.Errorf("task %d: %s names itself", def.Number, dep.Kind)
				}
				if b < 1 || b > n {
					return fmt.Errorf(
						"task %d: %s names task %d, which this plan does not define",
						def.Number, dep.Kind, b)
				}
			}
		}
	}
	if cycle := findDependencyCycle(defs); cycle != nil {
		return fmt.Errorf("dependency cycle among tasks %v", cycle)
	}
	return nil
}

// findDependencyCycle walks the three dependency lists depth-first and returns the task
// numbers on the first cycle found, or nil if the graph is acyclic. Numbers
// are visited in order so the result is deterministic.
func findDependencyCycle(defs []PlanTask) []int {
	byNumber := make(map[int]PlanTask, len(defs))
	numbers := make([]int, 0, len(defs))
	for _, def := range defs {
		byNumber[def.Number] = def
		numbers = append(numbers, def.Number)
	}
	slices.Sort(numbers)

	const (
		white = iota
		gray
		black
	)
	color := make(map[int]int, len(defs))
	var stack []int
	var cycle []int

	var visit func(n int) bool
	visit = func(n int) bool {
		color[n] = gray
		stack = append(stack, n)
		for _, b := range slices.Concat(byNumber[n].SpecDependsOn, byNumber[n].BuildDependsOn, byNumber[n].DeployDependsOn) {
			switch color[b] {
			case white:
				if visit(b) {
					return true
				}
			case gray:
				if i := slices.Index(stack, b); i >= 0 {
					cycle = slices.Clone(stack[i:])
				}
				return true
			}
		}
		stack = stack[:len(stack)-1]
		color[n] = black
		return false
	}

	for _, n := range numbers {
		if color[n] == white {
			if visit(n) {
				return cycle
			}
		}
	}
	return nil
}

// IsCoverageOnlyPlan reports whether d is a plan that records coverage and
// mints nothing: no "## Tasks" heading at all, but at least one covers or
// defers entry. Accepting such a plan is what puts its claims in force, since
// the aggregate coverage query reads accepted-or-superseded plans only
// (WL-REQ-186) — a retroactive backfill of work already built has nothing to
// mint and would otherwise be stuck in draft forever.
//
// The absence has to be total, because "declares no tasks" and "declares them
// wrongly" look alike from here and only the second is an authoring mistake
// worth refusing. So a "## Tasks" heading that declares nothing, and any
// heading at all that was reaching for the task format ("## Task 1", the
// hyphen and en-dash near misses planTaskHeadingRE rejects), both leave this
// false and stay PlanTasks' error.
func IsCoverageOnlyPlan(d *Document) bool {
	if d.Frontmatter == nil {
		return false
	}
	if len(d.Frontmatter.CoverageEntries()) == 0 && len(d.Frontmatter.Defers) == 0 {
		return false
	}
	return DeclaresNoTasks(d)
}

// DeclaresNoTasks is IsCoverageOnlyPlan's body half: no "## Tasks" heading and
// no heading reaching for the task format. The store asks it of a stored
// body, whose coverage is in doc_edges rather than a header (WL-REQ-168).
func DeclaresNoTasks(d *Document) bool {
	for _, sec := range d.Sections {
		title := strings.TrimSpace(sec.Title)
		if sec.Level == 2 && title == "Tasks" {
			return false
		}
		if taskishHeadingRE.MatchString(title) {
			return false
		}
	}
	return true
}

// taskishHeadingRE matches a heading reaching for the task-declaration format
// of WL-REQ-172 — anything opening with "Task" followed by a number. It is
// deliberately looser than planTaskHeadingRE: its job is to spot a plan that
// meant to declare tasks and got the spelling wrong, so that IsCoverageOnlyPlan
// leaves it to PlanTasks' error rather than accepting it as minting nothing.
var taskishHeadingRE = regexp.MustCompile(`^Tasks?\s+\d`)

// PlanTaskTitle is the declaration title of a task heading's Title ("Extract
// the hot paths" of "Task 1 — Extract the hot paths"), and false when the
// heading declares no task. The title is the key a minted task keeps
// (tasks.plan_task_key).
func PlanTaskTitle(heading string) (string, bool) {
	m := planTaskHeadingRE.FindStringSubmatch(strings.TrimSpace(heading))
	if m == nil {
		return "", false
	}
	return strings.TrimSpace(m[2]), true
}

// AnnotatePlanTaskHeadings names the minted task in every `### Task N — Title`
// heading of a plan body: "### Task 1 — Extract the hot paths (WL-312)". ids
// maps a declaration title — tasks.plan_task_key, the title recorded when the
// task was minted — to that task's id; a heading with no entry is left alone,
// which is what a draft plan and a retitled declaration both look like.
//
// This rewrites the markdown a page renders, never the stored body. The id is
// added as bare text because internal/mdrender's autolinker turns a task id in
// prose into a link to its page.
//
// A heading's anchor and spacing survive because the id is spliced in at the
// end of the title, and what counts as a task heading is decided by the same
// two expressions PlanTasks parses with, so the two cannot drift.
func AnnotatePlanTaskHeadings(body string, ids map[string]string) string {
	if len(ids) == 0 {
		return body
	}
	textIdx := heading.SubexpIndex("text")
	lines := strings.Split(body, "\n")
	var fence string
	for i, line := range lines {
		if fence != "" {
			if mdfence.Closes(line, fence) {
				fence = ""
			}
			continue
		}
		if fence, _ = mdfence.Open(line); fence != "" {
			continue
		}
		loc := heading.FindStringSubmatchIndex(strings.TrimRight(line, "\r"))
		if loc == nil || loc[2*textIdx] < 0 {
			continue
		}
		text := line[loc[2*textIdx]:loc[2*textIdx+1]]
		m := planTaskHeadingRE.FindStringSubmatch(strings.TrimSpace(text))
		if m == nil {
			continue
		}
		id, ok := ids[strings.TrimSpace(m[2])]
		if !ok {
			continue
		}
		end := loc[2*textIdx+1]
		lines[i] = line[:end] + " (" + id + ")" + line[end:]
	}
	return strings.Join(lines, "\n")
}
