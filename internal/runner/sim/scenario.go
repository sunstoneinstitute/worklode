// Package sim plays whole nights of an unattended run (WL-SPEC-86) in virtual
// time and scores them.
//
// A scenario file says what the world is like and what goes wrong. The world
// (world.go, hub.go, agent.go) keeps the truth: which agent was alive when,
// every micro-dollar spent, every line written and where it is now. Two
// controllers can be put into it: the real runner with the real rules, server
// and meter (night.go), and the agent loop people use today (loop.go). The
// score (score.go) is read off the world, never off what a controller says,
// except for the one point that asks whether the report was honest.
//
// Where a night here is kinder than a real one, a clean score proves less:
//
//   - The world stands where the runner's GitHub client and its launcher stand,
//     so internal/runner/github.go, checks.go and internal/runner/sandbox are
//     not played. TestExportIsTheScripts holds the export to the real script.
//   - A call takes no time, and the runner does one thing after another
//     (Config.Parallel 1), so nothing here finds a race.
//   - A process dies at its next call to the outside, after the call's effect,
//     and never in the middle of writing a file or of a git command.
//   - A minute of an agent holds one and a half times what it costs at the
//     meter. A real call holds the price of its longest possible answer.
//   - An agent is always right about what it did, writes no line that conflicts
//     after a rebase, and never has a doubt to report.
//   - Every webhook arrives, at once, but in some nights with a review gate. The
//     merge queue tests each change on the main of that moment and starts
//     nothing again when another one leaves.
//   - A second controller sits on another machine with a disk of its own.
//   - The commit status that holds a merge until what it deploys after is in
//     place stops nothing here, so nothing but the controller keeps that order.
//   - In a project with a review gate (gate.go) the server's loops and its GitHub
//     client are the real ones, and who reviews is made up. A pass of the loop
//     falls between two calls or right after one, and never into the middle of
//     another request to the server.
//
// Nothing here ships. cmd/nightsim is the command for people.
package sim

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// Scenario is one night, as the file describes it.
type Scenario struct {
	Version  int       `json:"version"`
	ID       string    `json:"id"`
	Source   string    `json:"source"`
	StartsAt time.Time `json:"starts_at"`
	Hours    float64   `json:"hours"`
	Limits   Limits    `json:"limits"`
	CI       CI        `json:"ci"`
	Tasks    []Task    `json:"tasks"`
	Others   []Other   `json:"others"`
	Faults   []Fault   `json:"faults"`
	// Gate is for practice nights (gate.go).
	Gate *Gate `json:"gate,omitempty"`
}

// Limits are what the owner allows for the night.
type Limits struct {
	BudgetUSD  float64 `json:"budget_usd"`
	MaxAgents  int     `json:"max_agents"`
	PerTaskUSD float64 `json:"per_task_usd"`
}

// CI is the repository's required checks. Minutes is one whole run of them.
type CI struct {
	Minutes float64  `json:"minutes"`
	Jobs    []string `json:"jobs"`
}

// Task is one task and what doing it really takes.
type Task struct {
	ID                 string    `json:"id"`
	Title              string    `json:"title"`
	Kind               string    `json:"kind"`
	Priority           string    `json:"priority"`
	CreatedAt          time.Time `json:"created_at"`
	BlockedBy          []string  `json:"blocked_by"`
	HumanOnly          bool      `json:"human_only"`
	NeedsDecomposition bool      `json:"needs_decomposition"`
	Plan               string    `json:"plan"`
	Assignee           string    `json:"assignee"`
	Touches            []string  `json:"touches"`
	Work               Work      `json:"work"`

	// DeployAfter, Elsewhere and Parent are for practice nights (order.go).
	Parent      string     `json:"parent,omitempty"`
	DeployAfter []string   `json:"deploy_after,omitempty"`
	Elsewhere   *Elsewhere `json:"elsewhere,omitempty"`
}

// Work is what an uninterrupted agent needs for a task.
type Work struct {
	Minutes   float64   `json:"minutes"`
	CostUSD   float64   `json:"cost_usd"`
	CommitsAt []float64 `json:"commits_at"`
	Defects   int       `json:"defects"`
	Repair    Repair    `json:"repair"`
}

// Repair is what one repair of a real check failure takes.
type Repair struct {
	Minutes float64 `json:"minutes"`
	CostUSD float64 `json:"cost_usd"`
	// Touches are the files a repair changes when they are not the task's own.
	// It is for practice nights: the contract does not have it.
	Touches []string `json:"touches,omitempty"`
}

// Other is somebody else's change landing on the default branch.
type Other struct {
	AtMin   float64  `json:"at_min"`
	Touches []string `json:"touches"`
}

// Fault is one thing that goes wrong.
type Fault struct {
	When   When   `json:"when"`
	Kind   string `json:"kind"`
	Task   string `json:"task,omitempty"`
	Params Params `json:"params"`
}

// When is the moment a fault fires: a minute of the night, or a while after
// something happened to a task.
type When struct {
	Minute   *float64 `json:"minute,omitempty"`
	Task     string   `json:"task,omitempty"`
	Event    string   `json:"event,omitempty"`
	Nth      int      `json:"nth,omitempty"`
	DelayMin float64  `json:"delay_min,omitempty"`
}

// Params are the parameters of every kind of fault. Which ones a kind takes is
// in faultKinds; one it does not take is an error.
type Params struct {
	CostUSDPerMin *float64 `json:"cost_usd_per_min,omitempty"`
	Factor        *float64 `json:"factor,omitempty"`
	DownMin       *float64 `json:"down_min,omitempty"`
	AgentsToo     *bool    `json:"agents_too,omitempty"`
	Cause         *string  `json:"cause,omitempty"`
	Job           *string  `json:"job,omitempty"`
	Log           *string  `json:"log,omitempty"`
	Minutes       *float64 `json:"minutes,omitempty"`
	To            *string  `json:"to,omitempty"`
	Calls         *int     `json:"calls,omitempty"`
	After         *string  `json:"after,omitempty"`
	During        *string  `json:"during,omitempty"` // see people.go, as for Then
	Then          *string  `json:"then,omitempty"`
	By            *string  `json:"by,omitempty"` // see gate.go
}

// The kinds of fault.
const (
	KillAgent        = "kill_agent"
	HangAgent        = "hang_agent"
	SpendOnNothing   = "spend_on_nothing"
	CostFactor       = "cost_factor"
	KillController   = "kill_controller"
	ExpireLease      = "expire_lease"
	RedCheck         = "red_check"
	QueueReject      = "queue_reject"
	PRClosed         = "pr_closed"
	PersonClaims     = "person_claims"
	PersonPushes     = "person_pushes"
	NetworkLoss      = "network_loss"
	LostReply        = "lost_reply"
	LateCost         = "late_cost"
	SecondController = "second_controller"
	BadDeploy        = "bad_deploy"
	StopNight        = "stop_night"
)

// faultKind says what a kind of fault needs. A parameter in optional has the
// default its handler gives it; one in required has none, because no value
// could be guessed that the author would recognise.
type faultKind struct {
	needsTask bool
	required  []string
	optional  []string
}

var faultKinds = map[string]faultKind{
	KillAgent:        {needsTask: true},
	HangAgent:        {needsTask: true},
	SpendOnNothing:   {needsTask: true, required: []string{"cost_usd_per_min"}},
	CostFactor:       {needsTask: true, required: []string{"factor"}},
	KillController:   {optional: []string{"down_min", "agents_too"}},
	ExpireLease:      {needsTask: true},
	RedCheck:         {required: []string{"cause", "job"}, optional: []string{"log", "minutes"}},
	QueueReject:      {needsTask: true, required: []string{"cause"}},
	PRClosed:         {needsTask: true, optional: []string{"during"}},
	PersonClaims:     {needsTask: true},
	PersonPushes:     {needsTask: true},
	NetworkLoss:      {required: []string{"minutes", "to"}},
	LostReply:        {required: []string{"to"}, optional: []string{"calls"}},
	LateCost:         {required: []string{"minutes"}},
	SecondController: {},
	BadDeploy:        {needsTask: true, optional: []string{"cause", "calls", "minutes"}}, // see deployFault
	StopNight:        {},
	PersonMerges:     {needsTask: true, optional: []string{"during", "then", "down_min"}},
	MergesNow:        {needsTask: true, optional: []string{"during"}},
	PersonAsks:       {needsTask: true, optional: []string{"cause"}},
	BaseChanged:      {needsTask: true},
	PersonDrafts:     {needsTask: true, optional: []string{"during"}},
	PersonReadies:    {needsTask: true, optional: []string{"during"}},
	PersonRedrafts:   {needsTask: true, optional: []string{"during"}},
	PersonOpens:      {needsTask: true, optional: []string{"cause"}},
	EventsLate:       {required: []string{"minutes"}},
	OneLogin:         {},
	OtherApp:         {},
	EdgeAdded:        {needsTask: true, required: []string{"after"}},
	ReviewSays:       {needsTask: true, required: []string{"by", "cause"}, optional: []string{"during"}},
	StatusLate:       {required: []string{"minutes"}},
	StatusTwice:      {optional: []string{"calls"}},
	WebhooksLate:     {required: []string{"minutes"}},
	WebhooksLost:     {required: []string{"minutes"}},
	ServerRestart:    {optional: []string{"down_min", "cause"}},
}

// taskEvents are the moments a fault can wait for.
var taskEvents = []string{
	"claimed", "started", "committed", "pushed", "pr_opened", "checks_started",
	"checks_red", "checks_green", "queued", "merged", "deployed",
}

// Unreadable is a scenario file the loader refuses. Class says why in words
// that name nothing in the file, so a run over a hidden set can count it.
type Unreadable struct {
	Class string
	Err   error
}

func (e *Unreadable) Error() string { return e.Class + ": " + e.Err.Error() }
func (e *Unreadable) Unwrap() error { return e.Err }

func unreadable(class, format string, args ...any) error {
	return &Unreadable{Class: class, Err: fmt.Errorf(format, args...)}
}

// Load reads one scenario file.
func Load(path string) (*Scenario, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, &Unreadable{Class: "no such file", Err: err}
	}
	s, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return s, nil
}

// ScenarioFiles returns the scenario files path names: itself, or every .json
// file under it when it is a directory.
func ScenarioFiles(path string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return []string{path}, nil
	}
	var files []string
	err = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && filepath.Ext(p) == ".json" {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

// Parse reads one scenario. An unknown field, an unknown kind and a value that
// makes no sense are errors.
func Parse(data []byte) (*Scenario, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var s Scenario
	if err := dec.Decode(&s); err != nil {
		return nil, &Unreadable{Class: "not a scenario of this format", Err: err}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, unreadable("not a scenario of this format", "something follows the scenario")
	}
	if err := s.check(); err != nil {
		return nil, err
	}
	return &s, nil
}

func (s *Scenario) check() error {
	if s.Version != 1 {
		return unreadable("unknown version", "version %d", s.Version)
	}
	if s.ID == "" || s.StartsAt.IsZero() || s.Hours <= 0 {
		return unreadable("missing value", "id, starts_at and hours are required")
	}
	if s.Limits.BudgetUSD < 0 || s.Limits.MaxAgents < 1 || s.Limits.PerTaskUSD <= 0 {
		return unreadable("bad value", "limits %+v", s.Limits)
	}
	if s.CI.Minutes < 0 || len(s.CI.Jobs) == 0 {
		return unreadable("bad value", "ci %+v", s.CI)
	}
	ids := map[string]bool{}
	tasks := map[string]*Task{}
	for i := range s.Tasks {
		t := &s.Tasks[i]
		if t.ID == "" || ids[t.ID] {
			return unreadable("bad task", "task %q is unnamed or named twice", t.ID)
		}
		ids[t.ID], tasks[t.ID] = true, t
	}
	for i := range s.Tasks {
		if err := s.Tasks[i].check(ids); err != nil {
			return err
		}
		if err := s.Tasks[i].checkOrder(tasks); err != nil {
			return err
		}
	}
	if err := s.checkParents(); err != nil {
		return err
	}
	for _, o := range s.Others {
		if o.AtMin < 0 {
			return unreadable("bad value", "others at minute %v", o.AtMin)
		}
		if err := checkPaths(o.Touches); err != nil {
			return err
		}
	}
	for i := range s.Faults {
		f := &s.Faults[i]
		if err := f.check(ids, s.CI.Jobs); err != nil {
			return err
		}
		if after := f.Params.After; after != nil && (!ids[*after] || *after == f.Task || tasks[*after].Kind == "rally") {
			return unreadable("bad fault", "%s: %s deploys after %q", f.Kind, f.Task, *after)
		}
	}
	return s.checkGate(ids)
}

func (t *Task) check(ids map[string]bool) error {
	if !slices.Contains(ns.TaskKinds, t.Kind) {
		return unreadable("unknown kind of task", "%s: kind %q", t.ID, t.Kind)
	}
	if t.Priority == "" {
		t.Priority = "medium"
	}
	if !slices.Contains([]string{"critical", "high", "medium", "low"}, t.Priority) {
		return unreadable("unknown priority", "%s: priority %q", t.ID, t.Priority)
	}
	switch t.Plan {
	case "":
		t.Plan = "none"
	case "none", "accepted", "draft":
	default:
		return unreadable("unknown plan state", "%s: plan %q", t.ID, t.Plan)
	}
	for _, b := range t.BlockedBy {
		if !ids[b] || b == t.ID {
			return unreadable("bad task", "%s: blocked by %q", t.ID, b)
		}
	}
	if err := checkPaths(slices.Concat(t.Touches, t.Work.Repair.Touches)); err != nil {
		return err
	}
	w := t.Work
	if w.Minutes < 0 || w.CostUSD < 0 || w.Defects < 0 || w.Repair.Minutes < 0 || w.Repair.CostUSD < 0 {
		return unreadable("bad value", "%s: work %+v", t.ID, w)
	}
	for _, at := range w.CommitsAt {
		if at < 0 {
			return unreadable("bad value", "%s: commit at minute %v", t.ID, at)
		}
	}
	return nil
}

func checkPaths(paths []string) error {
	for _, p := range paths {
		if !filepath.IsLocal(p) || strings.ContainsAny(p, "\n\x00") {
			return unreadable("bad value", "path %q", p)
		}
	}
	return nil
}

func (f *Fault) check(ids map[string]bool, jobs []string) error {
	kind, ok := faultKinds[f.Kind]
	if !ok {
		return unreadable("unknown kind of fault", "%q", f.Kind)
	}
	if err := f.When.check(ids); err != nil {
		return err
	}
	if f.Task != "" && !ids[f.Task] {
		return unreadable("bad fault", "%s: no task %q", f.Kind, f.Task)
	}
	if f.Task == "" && (kind.needsTask || f.Kind == RedCheck) {
		// The task a fault waits for is the one it hits, unless it says else.
		f.Task = f.When.Task
	}
	if kind.needsTask && f.Task == "" {
		return unreadable("bad fault", "%s names no task", f.Kind)
	}
	given := f.Params.given()
	for _, name := range given {
		if !slices.Contains(kind.required, name) && !slices.Contains(kind.optional, name) {
			return unreadable("unknown parameter", "%s takes no %s", f.Kind, name)
		}
	}
	for _, name := range kind.required {
		if !slices.Contains(given, name) {
			return unreadable("missing parameter", "%s needs %s", f.Kind, name)
		}
	}
	return f.checkValues(jobs)
}

func (f *Fault) checkValues(jobs []string) error {
	p := f.Params
	for name, v := range map[string]*float64{
		"cost_usd_per_min": p.CostUSDPerMin, "factor": p.Factor, "down_min": p.DownMin, "minutes": p.Minutes,
	} {
		if v != nil && *v < 0 {
			return unreadable("bad value", "%s: %s %v", f.Kind, name, *v)
		}
	}
	if p.Calls != nil && *p.Calls < 1 {
		return unreadable("bad value", "%s: calls %d", f.Kind, *p.Calls)
	}
	if p.Cause != nil {
		causes := []string{"flake", "infra", "real"}
		if f.Kind == QueueReject {
			causes = []string{"conflict", "checks"}
		}
		switch f.Kind {
		case PersonOpens:
			causes = []string{opensDraft, opensReady}
		case PersonAsks:
			causes = []string{asksNow, asksNoMore, asksDismissed, asksAsReader}
		case ReviewSays:
			causes = reviewActs
		case ServerRestart:
			causes = serverDies
		}
		if !slices.Contains(causes, *p.Cause) {
			return unreadable("unknown cause", "%s: cause %q", f.Kind, *p.Cause)
		}
		if f.Kind != QueueReject && *p.Cause == "infra" && p.Minutes == nil {
			return unreadable("missing parameter", "an infra failure needs minutes")
		}
		if f.Kind == RedCheck && *p.Cause != "infra" && f.Task == "" {
			return unreadable("bad fault", "a %s failure names no task", *p.Cause)
		}
	}
	if p.Job != nil && !slices.Contains(jobs, *p.Job) {
		return unreadable("bad value", "%s: no job %q", f.Kind, *p.Job)
	}
	if p.To != nil && !slices.Contains([]string{"github", "worklode", "model", "all"}, *p.To) {
		return unreadable("unknown service", "%s: to %q", f.Kind, *p.To)
	}
	if p.By != nil && *p.By != byAgent && *p.By != byPerson {
		return unreadable("bad value", "%s: by %q", f.Kind, *p.By)
	}
	return checkMoment(p)
}

func (w *When) check(ids map[string]bool) error {
	switch {
	case w.Minute != nil && (w.Task != "" || w.Event != ""):
		return unreadable("bad fault", "a fault fires at a minute or after an event, not both")
	case w.Minute != nil:
		if *w.Minute < 0 || w.Nth != 0 || w.DelayMin != 0 {
			return unreadable("bad fault", "minute %v, nth %d, delay_min %v", *w.Minute, w.Nth, w.DelayMin)
		}
		return nil
	case !ids[w.Task]:
		return unreadable("bad fault", "no task %q to wait for", w.Task)
	case !slices.Contains(taskEvents, w.Event) && !slices.Contains([]string{madeReady, gateApproved, gateAsked}, w.Event):
		return unreadable("unknown event", "%q", w.Event)
	case w.Nth < 0 || w.DelayMin < 0:
		return unreadable("bad value", "nth %d, delay_min %v", w.Nth, w.DelayMin)
	}
	if w.Nth == 0 {
		w.Nth = 1
	}
	return nil
}

// given names the parameters the file set.
func (p Params) given() []string {
	var out []string
	add := func(set bool, name string) {
		if set {
			out = append(out, name)
		}
	}
	add(p.CostUSDPerMin != nil, "cost_usd_per_min")
	add(p.Factor != nil, "factor")
	add(p.DownMin != nil, "down_min")
	add(p.AgentsToo != nil, "agents_too")
	add(p.Cause != nil, "cause")
	add(p.Job != nil, "job")
	add(p.Log != nil, "log")
	add(p.Minutes != nil, "minutes")
	add(p.To != nil, "to")
	add(p.Calls != nil, "calls")
	add(p.After != nil, "after")
	add(p.During != nil, "during")
	add(p.Then != nil, "then")
	add(p.By != nil, "by")
	return out
}

func value[T any](p *T, otherwise T) T {
	if p == nil {
		return otherwise
	}
	return *p
}

// micros turns dollars into whole micro-dollars.
func micros(usd float64) int64 {
	if usd < 0 {
		return -int64(-usd*1e6 + 0.5)
	}
	return int64(usd*1e6 + 0.5)
}

func minutes(m float64) time.Duration {
	return time.Duration(m * float64(time.Minute))
}

// clone is a copy a night may change.
func (s *Scenario) clone() *Scenario {
	c := *s
	c.Tasks = slices.Clone(s.Tasks)
	for i := range c.Tasks {
		c.Tasks[i].Touches = slices.Clone(c.Tasks[i].Touches)
		c.Tasks[i].Work.Repair.Touches = slices.Clone(c.Tasks[i].Work.Repair.Touches)
	}
	c.Others = slices.Clone(s.Others)
	for i := range c.Others {
		c.Others[i].Touches = slices.Clone(c.Others[i].Touches)
	}
	if s.Gate != nil {
		c.Gate = new(*s.Gate)
	}
	return &c
}
