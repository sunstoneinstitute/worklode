import type { Ok } from "./typed"

// The dummy database MSW answers from. Held in memory: changes last until
// a reload (or, in tests, until resetDb() after each test).

function seed() {
  const me: Ok<"/api/v1/whoami", "get"> = { id: "actor-1", kind: "human", admin: false }
  const projects: NonNullable<Ok<"/api/v1/projects", "get">["projects"]> = [
    {
      id: "p1",
      key: "WL",
      name: "Worklode",
      horizon: "standing",
      repos: [{ repo: "sunstoneinstitute/worklode" }, { repo: "sunstoneinstitute/worklode-design" }],
    },
    { id: "p2", key: "DP", name: "Data platform", horizon: "bounded", repos: [{ repo: "sunstoneinstitute/data-platform" }] },
  ]
  const crew: CrewMember[] = [
    { actor: "stig", display_name: "Stig Bakken" },
    { actor: "ada", display_name: "Ada Lovelace" },
    { actor: "bob", display_name: "Bob" },
  ]
  // Each project's Crew roster, by project id
  const participants: Record<string, CrewMember[]> = {
    p1: [
      { actor: "stig", display_name: "Stig Bakken", roles: ["owner"], lead: true },
      { actor: "ada", display_name: "Ada Lovelace", roles: ["member"], lead: false },
    ],
    p2: [],
  }
  // Each project's pending lead handoff, by project id (WL-REQ-1605)
  const leadHandoffs: Record<string, LeadHandoff> = {}
  const tasks: Task[] = [
    { id: "WL-1", project: "p1", title: "Draft launch copy", state: "in_progress", priority: "high", assignee: "stig", due: "2026-10-30" },
    { id: "WL-2", project: "p1", title: "Audit icon set", state: "ready", priority: "medium", assignee: "", due: "" },
    { id: "DP-1", project: "p2", title: "Load the glacier data", state: "ready", priority: "low", assignee: "ada", due: "2026-11-02" },
  ]
  // GET /api/v1/projects/{id}/summary, by project id. Static: the server
  // derives it from the tasks, the mock does not. WL-1 is past due from
  // 2026-10-31 on.
  const summaries: Record<string, Ok<"/api/v1/projects/{id}/summary", "get">> = {
    p1: {
      past_due: [{ id: "WL-1", label: "Draft launch copy", due: "2026-10-30", url: "/projects/p1/feature/1" }],
      awaiting_review: [{ id: "WL-SPEC-3", label: "Launch plan", due: "", url: "/projects/p1/spec/3" }],
      workloads: [
        {
          actor: "stig",
          availability: "overbooked",
          done: 0,
          total: 1,
          past_due: [{ id: "WL-1", label: "Draft launch copy", due: "2026-10-30", url: "/projects/p1/feature/1" }],
          upcoming: [],
          awaiting_review: [],
        },
        { actor: "ada", availability: "open", done: 0, total: 0, past_due: [], upcoming: [], awaiting_review: [] },
      ],
    },
    p2: { past_due: [], awaiting_review: [], workloads: [] },
  }
  // GET /api/v1/projects/{id}/setups and .../merged-tasks, by project id.
  // Placeholder models and round numbers: none of this is a measured result.
  const baseline = { agent: "claude-code", model: "model-base", effort: "high" }
  const setups: Record<string, Ok<"/api/v1/projects/{id}/setups", "get">> = {
    p1: {
      project: "p1",
      kinds: [
        {
          kind: "feature",
          status: "baseline",
          setup: baseline,
          baseline,
          reason: "example reason: no cheaper setup is proven yet",
          risk_points: 10,
          risk_default: true,
          tasks: 1,
          evidence: [],
        },
        { kind: "bug", status: "none", baseline, reason: "no trials of bug tasks yet", risk_points: 5, risk_default: false, tasks: 0, evidence: [] },
      ],
    },
    p2: { project: "p2", kinds: [] },
  }
  const mergedTasks: Record<string, Ok<"/api/v1/projects/{id}/merged-tasks", "get">> = {
    p1: {
      project: "p1",
      currency: "USD",
      periods: [
        {
          label: "all",
          totals: [
            { kind: "", tasks: 3, covered: 1, cost: "10.000000", cost_per_task: "10.000000", cost_median: "10.000000", first_checks_passed: 1, first_checks_known: 2, reopened: 0, with_fixes: 1 },
            { kind: "bug", tasks: 1, covered: 0, first_checks_passed: 0, first_checks_known: 0, reopened: 0, with_fixes: 0 },
            { kind: "feature", tasks: 2, covered: 1, cost: "10.000000", cost_per_task: "10.000000", cost_median: "10.000000", first_checks_passed: 1, first_checks_known: 2, reopened: 0, with_fixes: 1 },
          ],
        },
      ],
      tasks: [
        {
          task: "WL-13",
          title: "Example feature",
          kind: "feature",
          merged_at: "2026-10-30T09:00:00Z",
          prs: [{ repo: "sunstoneinstitute/worklode", number: 101, url: "https://github.com/sunstoneinstitute/worklode/pull/101" }],
          telemetry: "complete",
          cost_amount: "10.000000",
          setups: [{ ...baseline, cost_amount: "10.000000" }],
          intended: baseline,
          first_checks: "failed",
          reopened: false,
          fixes: ["WL-14"],
        },
        {
          task: "WL-12",
          title: "Example with an unpriced model",
          kind: "feature",
          merged_at: "2026-10-29T09:00:00Z",
          prs: [],
          telemetry: "partial",
          cost_amount: "1.000000",
          setups: [{ ...baseline, cost_amount: "1.000000" }, { agent: "claude-code", model: "model-new", effort: "low", unpriced_tokens: 5 }],
          intended: { agent: "claude-code", model: "model-new", effort: "low" },
          intended_chosen: true,
          first_checks: "passed",
          reopened: false,
          fixes: [],
        },
        {
          task: "WL-11",
          title: "Example bug nobody reported usage for",
          kind: "bug",
          merged_at: "2026-10-28T09:00:00Z",
          prs: [],
          telemetry: "none",
          setups: [],
          first_checks: "unknown",
          reopened: false,
          fixes: [],
        },
      ],
    },
    p2: { project: "p2", currency: "USD", periods: [{ label: "all", totals: [{ kind: "", tasks: 0, covered: 0 }] }], tasks: [] },
  }
  // Backbone documents and rules (GET /api/v1/docs, /api/v1/rules)
  const docs: Doc[] = [
    { id: 1, ref: "WL-SPEC-3", url: "/projects/p1/spec/3", version: 1, owner: "ada", project: "p1", kind: "spec", title: "Launch plan", status: "draft", updated_at: "2026-10-01T09:00:00Z" },
    { id: 2, ref: "WL-SPEC-4", url: "/projects/p1/spec/4", version: 2, project: "p1", kind: "spec", title: "Icon set", status: "accepted", updated_at: "2026-10-02T09:00:00Z" },
    { id: 3, ref: "WL-PLAN-5", url: "/projects/p1/plan/5", version: 1, project: "p1", kind: "plan", title: "Launch rollout", status: "accepted", updated_at: "2026-10-03T09:00:00Z" },
    { id: 6, ref: "WL-PLAN-6", url: "/projects/p1/plan/6", version: 3, project: "p1", kind: "plan", title: "Old rollout", status: "executed", updated_at: "2026-09-01T09:00:00Z" },
    { id: 4, ref: "DP-SPEC-1", url: "/projects/p2/spec/1", version: 1, project: "p2", kind: "spec", title: "Glacier schema", status: "draft", updated_at: "2026-10-04T09:00:00Z" },
  ]
  const rules: Rule[] = [
    { id: 10, ref: "WL-REQ-10", project: "p1", heading: "Launch copy is reviewed", kind: "requirement", status: "accepted" },
    { id: 11, ref: "WL-RULE-11", project: "p1", heading: "One icon font", kind: "invariant", status: "draft" },
    { id: 13, ref: "WL-REQ-13", project: "p1", heading: "Copy needs two reviews", kind: "requirement", status: "withdrawn" },
    { id: 12, ref: "DP-REQ-1", project: "p2", heading: "Glacier ids are stable", kind: "requirement", status: "draft" },
  ]
  // The documents register (WL-REQ-1798)
  const documents: ProjectDocument[] = [
    { id: "doc_000000000001", project: "p1", name: "Launch brief", category: "spec", type: "document", status: "draft", url: "https://docs.example.com/brief", source: "", milestone: "", due: "", date: "", participants: [] },
    { id: "doc_000000000002", project: "p1", name: "Kickoff notes", category: "meeting-notes", type: "document", status: "final", url: "", source: "", milestone: "", due: "", date: "2026-10-05", participants: ["stig", "ada"] },
    { id: "doc_000000000003", project: "p2", name: "Glacier dataset", category: "sources", type: "dataset", status: "final", url: "", source: "NSIDC", milestone: "", due: "", date: "", participants: [] },
    // An idea's source (GET /api/v1/ideas/{id}/sources)
    { id: "doc_000000000004", idea: "idea_000000000002", name: "Station registry", category: "sources", type: "dataset", status: "final", url: "", source: "WMO", milestone: "", due: "", date: "", participants: [] },
  ]
  // Ideas (WL-REQ-1799): private to their author until shared
  const ideas: Idea[] = [
    idea({ id: "idea_000000000001", author: "actor-1", title: "Glacier retreat explainer", type: "story-pitch", story_type: "data-story", submitted: "2026-10-10" }),
    idea({ id: "idea_000000000002", author: "ada", title: "Map every weather station", submitted: "2026-10-08", shared: "2026-10-09", task: "WL-3" }),
    // Another actor's private idea: the list never shows it
    idea({ id: "idea_000000000003", author: "bob", title: "Bob's secret", submitted: "2026-10-07" }),
  ]
  // Findings on shared ideas (WL-REQ-1800), by idea id; litmus tests newest first
  const litmusTests: Record<string, LitmusTest[]> = {
    idea_000000000002: [
      { id: "2", date: "2026-10-12", summary: "Strong fit once narrowed to one region.", recommendations: ["Start with the Alps."], round: 1 },
      { id: "1", date: "2026-10-09", summary: "Too broad as pitched.", recommendations: ["Pick a smaller set of stations."], round: 1 },
    ],
  }
  const preResearch: Record<string, PreResearch> = {
    idea_000000000002: { date: "2026-10-15", round: 1, findings: ["Station metadata is public through the WMO registry."] },
  }
  // LODE_INTAKE_PROJECT is set; false makes share answer 409
  const intakeConfigured: boolean = true
  // Body locks by "kind:id" (GET/POST/PUT/DELETE /api/v1/locks/{kind}/{id})
  const locks = new MockLocks()
  // Review threads on documents and rules (WL-REQ-1322)
  const threads: ReviewThread[] = []
  // Reviews (WL-REQ-1322): an open review of a p1 spec and one of a p2 spec, and guides by review id
  const reviews: Review[] = [
    { id: 1, subject: "doc", doc: 1, project: "p1", subject_ref: "WL-SPEC-3", subject_title: "Launch plan", subject_url: "/projects/p1/spec/3", state: "open", base_ref: "1", round: 0, opened_by: "ada", opened_by_name: "Ada Lovelace", opened_at: new Date(Date.now() - 3 * 86_400_000).toISOString(), reviewers: ["stig"], reviewer_names: ["Stig Bakken"], rounds: [], threads: [] },
    { id: 2, subject: "doc", doc: 4, project: "p2", subject_ref: "DP-SPEC-1", subject_title: "Glacier schema", subject_url: "/projects/p2/spec/1", state: "open", base_ref: "1", round: 0, opened_by: "bob", opened_by_name: "Bob", opened_at: new Date().toISOString(), reviewers: ["ada"], reviewer_names: ["Ada Lovelace"], rounds: [], threads: [] },
  ]
  const guides: Record<number, ReviewGuide> = {}
  return { reviews, guides, threads, me, projects, crew, participants, leadHandoffs, tasks, summaries, setups, mergedTasks, docs, rules, documents, ideas, litmusTests, preResearch, intakeConfigured, locks }
}

type BodyLock = Ok<"/api/v1/locks/{kind}/{id}", "get">

/** A held lock; `ended` is set when its session ends under the holder (unlocked, inactive, expired) */
export type MockLock = BodyLock & { ended?: { reason: string; by: string } }

export class MockLocks extends Map<string, MockLock> {
  /** Ends the lock's session the way the server's unlock or sweep does */
  end(key: string, ended: { reason: string; by: string }) {
    const lock = this.get(key)
    if (lock) lock.ended = ended
  }
}

export type Idea = Ok<"/api/v1/ideas/{id}", "get">
export type LitmusTest = NonNullable<Ok<"/api/v1/ideas/{id}/litmus-tests", "get">["litmus_tests"]>[number]

export type PreResearch = Ok<"/api/v1/ideas/{id}/pre-research", "get">

/** An idea with the server's defaults; status follows `shared` */
export function idea(fields: Partial<Idea> & { id: string; author: string }): Idea {
  return {
    title: "",
    body: "",
    type: "general",
    story_type: "",
    litmus_test_id: "",
    shared: "",
    task: "",
    submitted: "",
    ...fields,
    status: fields.shared ? "intake" : "private",
  }
}

/**
 * The intake-side routes' check (WL-REQ-1799): a shared idea, else the
 * error answer — 409 to a private idea's author, 404 to anyone else.
 */
export function sharedIdea(id: string): { idea: Idea } | { error: string; status: number } {
  const found = visibleIdea(id)
  if (!found) return { error: "idea not found", status: 404 }
  if (!found.shared) return { error: "idea not shared", status: 409 }
  return { idea: found }
}

/** What the store's visibility predicate lets the caller see: author = caller OR shared */
export function visibleIdea(id: string) {
  return db.ideas.find((i) => i.id === id && (i.author === db.me.id || i.shared))
}

export type Review = Ok<"/api/v1/reviews/{id}", "get">
export type ReviewGuide = Ok<"/api/v1/reviews/{id}/guide", "get">
export type ReviewThread = Ok<"/api/v1/threads/{tid}/resolve", "post">
export type Doc = NonNullable<Ok<"/api/v1/docs", "get">["docs"]>[number]
export type Rule = Ok<"/api/v1/rules", "get">[number]
export type ProjectDocument = NonNullable<Ok<"/api/v1/projects/{id}/documents", "get">["documents"]>[number]

export type Task = NonNullable<Ok<"/api/v1/tasks", "get">["tasks"]>[number]
export type CrewMember = NonNullable<Ok<"/api/v1/projects/{id}/participants", "get">["participants"]>[number]
export type LeadHandoff = NonNullable<Ok<"/api/v1/projects/{id}/participants", "get">["lead_handoff"]>

/** What GET /api/v1/projects/{id} answers, or undefined for an unknown id */
export function projectDetail(id: string): Ok<"/api/v1/projects/{id}", "get"> | undefined {
  const project = db.projects.find((p) => p.id === id)
  return project && { ...project, focus: [], labels: {}, settings: {}, has_specs: db.docs.some((d) => d.project === id && d.kind === "spec") }
}

export const db = seed()


/** Puts the dummy data back the way it started */
export function resetDb() {
  Object.assign(db, seed())
}
