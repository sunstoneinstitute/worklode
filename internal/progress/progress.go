// Package progress derives the WL-REQ-1335 progress model — plan state,
// requirement state, spec grouping, and the next act — from typed facts about
// a project's specs, plans and tasks. Every function is a pure function: no
// I/O, no clock, no imports beyond stdlib and internal/model. Derive never
// stores anything; a reader recomputes it per request (WL-REQ-1334).
package progress

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Input is what one project's corpus and task set look like to the
// derivation. A reader fills it (Task 4); tests fill it by hand.
type Input struct {
	Project string
	Specs   []Spec // what Derive reads
	// UserStories and NoUserStory are what DeriveByUserStory reads: every user
	// story, and the requirements that belong to none, by rule number.
	UserStories []UserStory
	NoUserStory []Section
	Plans       []Plan
	Rally       *model.RallyBand
	// Draft is the project's draft rally, the one WL-REQ-1784's footer
	// offers to confirm or discard. Nil when the project has none.
	Draft *model.RallyBand
}

// Spec is one spec document and the sections of it that arrange a requirement,
// in document order. Status and
// Owner are carried for WL-REQ-1783's Accept button, which is offered on a
// draft spec and enabled only for its owner; the derivation itself reads
// neither.
type Spec struct {
	Doc     int64
	Ref     string
	Title   string
	Status  string // draft | accepted | superseded
	Owner   string
	Updated time.Time
	// PlanningTask is the open design task about this spec, when one exists
	// (WL-RULE-179). WL-REQ-1783 shows it instead of the Plan button; the
	// derivation itself never reads it.
	PlanningTask string
	Sections     []Section
	// NoRuleSections is how many sections a spec has that arranges no rule yet,
	// 0 for any other spec. A plan covers rules, so none of them has one.
	NoRuleSections int
}

// Section is a section of a spec that arranges a requirement: no body text, the
// derivation never reads it. Only a requirement is work a plan builds once, so
// a spec heading, template text and a rule of any other kind are no Section.
type Section struct {
	Anchor  string
	Heading string
	Rule    string // the requirement's ref
	Depth   int
}

// Plan is one plan document: its covers edges, its requires list, and every
// task minted from it. Tasks includes abandoned ones; Derive drops them from
// every count and strip (WL-REQ-1335).
type Plan struct {
	Doc      int64
	Ref      string
	Title    string
	Status   string // draft | accepted | stale | withdrawn | superseded | executed
	Owner    string // WL-REQ-1783: the only actor who may accept it
	Covers   []Cover
	Requires []string
	// BlockedBy are the refs of the unfinished plans this plan is blockedBy
	// (WL-REQ-1962).
	BlockedBy []string
	Tasks     []Task
}

// UserStory is one user story and the requirements that refine it, directly or
// through other rules, by rule number.
type UserStory struct {
	Ref, Title   string
	Requirements []Section
}

// Cover is one covers edge from a plan to a rule, once per spec section that
// arranges the rule. Spec is 0 for a rule no spec arranges.
type Cover struct {
	Spec   int64
	Anchor string
	Rule   string // the rule's ref
}

// Task is one task minted from a plan. DoneState is the done_state of the
// repo it resolves to, "" when it has none (WL-REQ-1335).
type Task struct {
	ID, Title, State, DoneState, Position string
	// Stall is the task's StallReason for the reading subject, "" when landed.
	Stall string
	// BlockedBy is the task's first open blocker task id, "" when none.
	BlockedBy string
	// Turn is the task's TurnKind for the reading subject, "" unless Stall
	// is your_turn.
	Turn string
	// LeaseHolder is the actor holding a live lease, PRURL the open PR's URL.
	LeaseHolder, PRURL string
	// Merge is the open pull request WL-REQ-1785's button acts on, nil when
	// the task has none. A reader fills it with MergeAct.
	Merge *model.ProgressMerge
}

// CoverState pairs a Cover with the state of the plan that made it, so
// SectionState is testable without building any plan at all.
type CoverState struct {
	Cover
	PlanRef string
	State   string
}

// sectionRank is WL-REQ-1335's "furthest along" order, most complete first.
var sectionRank = []string{"built", "in_progress", "not_started", "no_record", "draft"}

// BarOrder is the order of WL-REQ-1336's bar: sectionRank plus "unplanned" at
// the end. It is exported because every renderer of the derived model orders
// requirement states by it.
var BarOrder = append(append([]string{}, sectionRank...), "unplanned")

// NoRequirements is the key of the group for specs that hold no requirement and
// have no other work open. There is nothing in them to build, so they are not
// built either, and no count includes them.
const NoRequirements = "no_requirements"

// NoUserStory is the key of the group that holds the one row for requirements
// outside every user story. No count includes it.
const NoUserStory = "no_user_story"

// groupOrder is WL-REQ-1335's fixed group order, which every view starts with.
var groupOrder = []string{"active", "planning", "no_record", "built"}

// actGroup is the group each kind of next act belongs in.
var actGroup = map[string]string{"in_progress": "active", "draft": "planning", "no_record": "no_record"}

// TaskClass is the one place WL-REQ-1335's task classification lives. A task
// is landed once its delivery rank (model.DeliveryRanks) reaches doneState's,
// the done_state of its repo (WL-REQ-85); with no repo (doneState "") it is
// landed at merged. `completed` is closed without a delivery (WL-REQ-1884), so
// it is landed under every doneState. Anything else past ready is active, so a
// state added to model.TaskStates lands in a class without touching this
// function; TestTaskClassPartitionsTaskStates fails the build until someone
// names the new state's class. Nothing else compares a task state to a literal.
func TaskClass(state, doneState string) string {
	if doneState == "" {
		doneState = "merged"
	}
	if rank := model.DeliveryRanks[state]; state == "completed" || rank > 0 && rank >= model.DeliveryRanks[doneState] {
		return "landed"
	}
	if state == "abandoned" {
		return "abandoned"
	}
	if slices.Index(model.TaskStates, state) > slices.Index(model.TaskStates, "ready") {
		return "active"
	}
	return "unstarted"
}

// PlanState is WL-REQ-1335's table: a plan's state from its document status and
// its minted tasks. Abandoned tasks are ignored.
func PlanState(status string, tasks []Task) string {
	switch status {
	case "draft":
		return "draft"
	case "superseded", "executed":
		return "built" // WL-REQ-186; executed is increment 3 R4's finished plan
	}
	var landed, active, unstarted int
	for _, t := range tasks {
		switch TaskClass(t.State, t.DoneState) {
		case "landed":
			landed++
		case "active":
			active++
		case "unstarted":
			unstarted++
		}
	}
	total := landed + active + unstarted
	switch {
	case total == 0:
		return "no_record"
	case landed == total:
		return "built"
	case landed > 0 || active > 0:
		return "in_progress"
	default:
		return "not_started"
	}
}

// SectionState is WL-REQ-1335: a requirement's state is the furthest-along state
// among its covers. One with no covers at all is unplanned.
func SectionState(covers []CoverState) string {
	if len(covers) == 0 {
		return "unplanned"
	}
	state, bestRank := "", len(sectionRank)
	for _, c := range covers {
		if r := slices.Index(sectionRank, c.State); r >= 0 && r < bestRank {
			bestRank = r
			state = c.State
		}
	}
	return state
}

// planInfo is a plan's state and derived strip, computed once and reused
// across every spec the plan covers.
type planInfo struct {
	Plan
	State        string
	TaskCells    []model.ProgressTask // abandoned tasks omitted, WL-REQ-1336
	Landed, Open int                  // Open is active plus unstarted
}

// Derive turns one project's facts into model.ProjectProgress, holding every
// rule of WL-REQ-1335.
func Derive(in Input) model.ProjectProgress {
	plans := planInfos(in.Plans)
	byGroup := make(map[string][]model.ProgressSpec, len(groupOrder)+1)
	var cells []model.ProgressSection
	for _, spec := range in.Specs {
		r := deriveRow(spec.Sections, plans,
			func(s Section) string { return s.Anchor },
			func(c Cover) (string, bool) { return c.Anchor, c.Spec == spec.Doc })
		if spec.NoRuleSections > 0 {
			// It stays in the group no figure counts, since it has no requirement.
			r.next = model.ProgressAct{Kind: "unplanned", Text: counted(spec.NoRuleSections, "section") + " unplanned"}
		}
		byGroup[r.group] = append(byGroup[r.group], model.ProgressSpec{
			Doc: spec.Doc, Ref: spec.Ref, Title: spec.Title, Updated: spec.Updated,
			Status:       spec.Status,
			Owner:        spec.Owner,
			PlanningTask: spec.PlanningTask,
			Group:        r.group,
			Next:         r.next,
			Sections:     r.sections,
			Plans:        r.plans,
			Counts:       r.counts,

			UnplannedSections: spec.NoRuleSections,
		})
		cells = append(cells, r.sections...)
	}

	out := model.ProjectProgress{Project: in.Project, Rally: in.Rally, Draft: in.Draft, Bar: bar(cells)}
	for _, key := range append(slices.Clone(groupOrder), NoRequirements) {
		specs := byGroup[key]
		sort.SliceStable(specs, func(i, j int) bool { return specs[i].Updated.After(specs[j].Updated) })
		out.Groups = append(out.Groups, model.ProgressGroup{Key: key, Specs: specs})
		countGroup(&out.Counts, key, len(specs))
	}
	return out
}

// DeriveByUserStory is Derive with a row per user story in place of the specs
// (WL-REQ-1844), by the same rules. One that no requirement refines needs
// planning: nothing builds it. The requirements outside every user story are one
// last row in a group of its own.
func DeriveByUserStory(in Input) model.ProjectProgress {
	plans := planInfos(in.Plans)
	byGroup := make(map[string][]model.ProgressUserStory, len(groupOrder)+1)
	var cells []model.ProgressSection
	add := func(ref, title, group string, requirements []Section) {
		has := make(map[string]bool, len(requirements))
		for _, req := range requirements {
			has[req.Rule] = true
		}
		r := deriveRow(requirements, plans,
			func(s Section) string { return s.Rule },
			func(c Cover) (string, bool) { return c.Rule, has[c.Rule] })
		if len(requirements) == 0 {
			r.group, r.next = "planning", model.ProgressAct{Kind: "unplanned", Text: "no requirement builds it"}
		}
		if group == "" {
			group = r.group
		}
		byGroup[group] = append(byGroup[group], model.ProgressUserStory{
			Ref: ref, Title: title, Group: group,
			Next: r.next, Sections: r.sections, Plans: r.plans, Counts: r.counts,
		})
		cells = append(cells, r.sections...)
	}
	for _, us := range in.UserStories {
		add(us.Ref, us.Title, "", us.Requirements)
	}
	if len(in.NoUserStory) > 0 {
		add("", "Requirements outside every user story", NoUserStory, in.NoUserStory)
	}

	out := model.ProjectProgress{Project: in.Project, Rally: in.Rally, Draft: in.Draft, Bar: bar(cells)}
	for _, key := range append(slices.Clone(groupOrder), NoUserStory) {
		out.Groups = append(out.Groups, model.ProgressGroup{Key: key, UserStories: byGroup[key]})
		countGroup(&out.Counts, key, len(byGroup[key]))
	}
	return out
}

// OwesPlan says whether a spec has something no plan covers: an unplanned
// requirement, or sections and no rule yet.
func OwesPlan(spec model.ProgressSpec) bool {
	return spec.UnplannedSections > 0 || slices.ContainsFunc(spec.Sections, func(sec model.ProgressSection) bool { return sec.State == "unplanned" })
}

// countGroup puts n rows in the count of the group key names. NoRequirements and
// NoUserStory have none.
func countGroup(counts *model.ProgressCounts, key string, n int) {
	switch key {
	case "active":
		counts.Active = n
	case "planning":
		counts.Planning = n
	case "no_record":
		counts.NoRecord = n
	case "built":
		counts.Built = n
	}
}

// bar counts requirements by state, in BarOrder. A requirement in several rows
// counts once.
func bar(cells []model.ProgressSection) []model.ProgressSlice {
	counts := make(map[string]int, len(BarOrder))
	seen := make(map[string]bool, len(cells))
	for _, c := range cells {
		if !seen[c.Rule] {
			seen[c.Rule] = true
			counts[c.State]++
		}
	}
	var out []model.ProgressSlice
	for _, state := range BarOrder {
		if n := counts[state]; n > 0 {
			out = append(out, model.ProgressSlice{State: state, Count: n})
		}
	}
	return out
}

// planInfos derives every plan's state and strip, in id order. A withdrawn plan
// covers nothing (WL-REQ-1335) and is left out; stale counts as accepted.
func planInfos(in []Plan) []planInfo {
	plans := make([]planInfo, 0, len(in))
	for _, p := range in {
		if p.Status == "withdrawn" {
			continue
		}
		pi := planInfo{Plan: p, State: PlanState(p.Status, p.Tasks)}
		for _, t := range p.Tasks {
			class := TaskClass(t.State, t.DoneState)
			if class == "abandoned" {
				continue
			}
			if class == "landed" {
				pi.Landed++
			} else {
				pi.Open++
			}
			cell := model.ProgressTask{
				ID: t.ID, Title: t.Title, State: t.State,
				Class: class, Position: t.Position, Merge: t.Merge, Stall: t.Stall,
				Turn: t.Turn, LeaseHolder: t.LeaseHolder, PRURL: t.PRURL,
			}
			if t.Stall == "blocked" {
				cell.BlockedBy = t.BlockedBy
			}
			if t.Merge != nil {
				cell.PR = t.Merge.Number
			}
			pi.TaskCells = append(pi.TaskCells, cell)
		}
		plans = append(plans, pi)
	}
	slices.SortStableFunc(plans, func(a, b planInfo) int { return cmp.Compare(a.Doc, b.Doc) })
	return plans
}

// row is what a spec's row and a user story's have in common.
type row struct {
	group    string
	next     model.ProgressAct
	sections []model.ProgressSection
	plans    []model.ProgressPlan
	counts   []model.ProgressSlice
}

// deriveRow derives one row: the state of each requirement in cells, the plans
// that cover the row, the next act and the group. covers says whether a covers
// edge is about this row, and which cell it covers, by the key cellKey gives.
func deriveRow(cells []Section, plans []planInfo, cellKey func(Section) string, covers func(Cover) (string, bool)) row {
	coverStates := make(map[string][]CoverState)
	var covering []planInfo
	for _, pi := range plans {
		found := false
		for _, c := range pi.Covers {
			key, ok := covers(c)
			if !ok {
				continue
			}
			found = true
			coverStates[key] = append(coverStates[key], CoverState{
				Cover: c, PlanRef: pi.Ref, State: pi.State,
			})
		}
		if found {
			covering = append(covering, pi)
		}
	}

	var sections []model.ProgressSection
	var sawActive, sawPlanning, sawNoRecord bool
	unplannedCount := 0
	for _, sec := range cells {
		states := coverStates[cellKey(sec)]
		state := SectionState(states)
		var coverPlans []string
		for _, c := range states {
			if !slices.Contains(coverPlans, c.PlanRef) { // two edges of one plan
				coverPlans = append(coverPlans, c.PlanRef)
			}
		}
		sections = append(sections, model.ProgressSection{
			Anchor: sec.Anchor, Heading: sec.Heading, Rule: sec.Rule, Depth: sec.Depth,
			State: state, Plans: coverPlans,
		})
		switch state {
		case "in_progress", "not_started":
			sawActive = true
		case "unplanned", "draft":
			sawPlanning = true
		case "no_record":
			sawNoRecord = true
		}
		if state == "unplanned" {
			unplannedCount++
		}
	}

	var rowPlans []model.ProgressPlan
	var openPlans, draftPlans, noRecordPlans []string
	var rowTasks []Task
	openTasks := 0
	for _, pi := range covering {
		rowTasks = append(rowTasks, pi.Tasks...)
		rowPlans = append(rowPlans, model.ProgressPlan{
			Doc: pi.Doc, Ref: pi.Ref, Title: pi.Title, Status: pi.Status,
			Owner: pi.Owner,
			State: pi.State, Requires: pi.Requires, BlockedBy: pi.BlockedBy, Tasks: pi.TaskCells,
			Landed: pi.Landed, Open: pi.Open,
		})
		switch pi.State {
		case "in_progress", "not_started":
			openPlans = append(openPlans, pi.Ref)
			openTasks += pi.Open
		case "draft":
			draftPlans = append(draftPlans, pi.Ref)
		case "no_record":
			noRecordPlans = append(noRecordPlans, pi.Ref)
		}
	}

	next := nextAct(len(sections), openTasks, openPlans, draftPlans, unplannedCount, noRecordPlans)
	groupKey := "built"
	switch {
	case sawActive:
		groupKey = "active"
	case sawPlanning:
		groupKey = "planning"
	case sawNoRecord:
		groupKey = "no_record"
	case actGroup[next.Kind] != "":
		// Every requirement is built, and a plan is still open: one for a
		// catalogue, or a second one for a requirement. The spec is not done.
		groupKey = actGroup[next.Kind]
	case len(sections) == 0:
		groupKey = NoRequirements
	}

	return row{
		group: groupKey, next: next, sections: sections, plans: rowPlans,
		counts: StallCounts(rowTasks, 0, 0),
	}
}

func counted(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// nextAct is WL-REQ-1335's next-act ladder: the first rule that applies wins.
func nextAct(requirements, openTasks int, openPlans, draftPlans []string, unplannedCount int, noRecordPlans []string) model.ProgressAct {
	switch {
	case len(openPlans) > 0:
		return model.ProgressAct{
			Kind:  "in_progress",
			Text:  fmt.Sprintf("%s in %s", counted(openTasks, "open task"), strings.Join(openPlans, ", ")),
			Plans: openPlans,
		}
	case len(draftPlans) > 0:
		return model.ProgressAct{
			Kind:  "draft",
			Text:  fmt.Sprintf("accept %s", strings.Join(draftPlans, ", ")),
			Plans: draftPlans,
		}
	case unplannedCount > 0:
		return model.ProgressAct{
			Kind: "unplanned",
			Text: counted(unplannedCount, "requirement") + " unplanned",
		}
	case len(noRecordPlans) > 0:
		return model.ProgressAct{
			Kind:  "no_record",
			Text:  fmt.Sprintf("no execution record for %s", strings.Join(noRecordPlans, ", ")),
			Plans: noRecordPlans,
		}
	case requirements == 0:
		return model.ProgressAct{Kind: "none", Text: "no requirements"}
	default:
		return model.ProgressAct{Kind: "none", Text: "nothing outstanding"}
	}
}
