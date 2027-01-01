import { HttpResponse, http } from "msw"
import { db } from "../db"
import type { Ok } from "../typed"

type Cockpit = Ok<"/api/v1/projects/{id}/cockpit", "get">

const minutesAgo = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()

/** A project with nothing set and nothing running */
export function emptyCockpit(id: string, name: string, key: string): Cockpit {
  return {
    canonical_url: `/projects/${id}`,
    project: { id, name, key },
    mode: { name: "operations", basis: { category: "declared", summary: "Existing Worklode project; no intake lifecycle facts are present" } },
    rally: undefined,
    pinned_focus: undefined,
    ranking_focus: [],
    next_decision: undefined,
    work: { in_progress: [], in_review: [], ready: [], blocked: [] },
    agent_sessions: [],
    secondary_concerns: [],
    repositories: [],
    cost: { days: [], totals: [] },
  }
}

/** The project p1 with every fact set */
export function fullCockpit(): Cockpit {
  return {
    ...emptyCockpit("p1", "Worklode", "WL"),
    rally: {
      id: "WL-30",
      title: "Ship the launch page",
      url: "/tasks/WL-30",
      done: 1,
      total: 3,
      open: [
        { id: "WL-1", title: "Draft launch copy", url: "/tasks/WL-1" },
        { id: "WL-2", title: "Audit icon set", url: "/tasks/WL-2" },
      ],
    },
    pinned_focus: {
      note: "Get the launch copy signed off.",
      pinned_by: { id: "ada", name: "Ada Lovelace" },
      pinned_at: "2026-10-20T08:15:00Z",
    },
    next_decision: {
      title: "Launch with or without the animation?",
      accountable: "stig",
      accountable_actor: { id: "stig", name: "Stig Bakken" },
      readiness: "The load-time test on slow phones.",
    },
    work: {
      in_progress: [
        {
          id: "WL-1",
          title: "Draft launch copy",
          state: "in_progress",
          priority: "high",
          url: "/tasks/WL-1",
          owner: { id: "stig", name: "Stig Bakken" },
          delegate: { id: "agent-one", name: "Agent One" },
          status_evidence: { category: "observed", summary: 'Observed: cli event "lease.claimed" (id 7) set state to in_progress' },
        },
      ],
      in_review: [],
      ready: [
        {
          id: "WL-2",
          title: "Audit icon set",
          state: "ready",
          priority: "medium",
          url: "/tasks/WL-2",
          status_evidence: { category: "declared", summary: "Declared: task state is ready (no recorded event)" },
        },
      ],
      blocked: [],
    },
    agent_sessions: [
      {
        task: "WL-1",
        task_title: "Draft launch copy",
        task_url: "/tasks/WL-1",
        actor: { id: "agent-one", name: "Agent One" },
        agent: "claude-code",
        agent_version: "2.1.112",
        started_at: minutesAgo(180),
        last_seen_at: minutesAgo(4),
      },
    ],
    secondary_concerns: [
      {
        kind: "blocker",
        title: "Audit icon set",
        url: "/tasks/WL-2",
        evidence: { category: "declared", summary: "WL-2 is ready and not claimed. It has held up 2 tasks for 7 days." },
        holds: [
          { id: "WL-4", title: "Publish the icon set", url: "/tasks/WL-4", priority: "high" },
          { id: "WL-5", title: "Print the poster", url: "/tasks/WL-5", priority: "low", waits_for: ["WL-4"] },
        ],
      },
      {
        kind: "blocker",
        title: "Pick a photographer",
        url: "/tasks/WL-6",
        evidence: { category: "declared", summary: "WL-6 is ready and not claimed. It has held up 1 task for 2 days." },
        holds: [{ id: "WL-7", title: "Shoot the cover", url: "/tasks/WL-7", priority: "low" }],
      },
    ],
    waiting_documents: [
      {
        ref: "WL-SPEC-3",
        title: "Launch plan",
        kind: "spec",
        url: "/projects/p1/spec/3#review",
        project: "p1",
        project_name: "Worklode",
        submitted_by: { id: "ada", name: "Ada Lovelace" },
        submitted_at: minutesAgo(3 * 24 * 60),
        needs_reviewer: false,
      },
    ],
    cost: {
      days: [],
      totals: [{ currency: "USD", cost_amount: "41.237000", unpriced_tokens: 1_640_000, overhead: { cost_amount: "3.500000", unpriced_tokens: 0 } }],
    },
  }
}

export const handlers = [
  http.get("/api/v1/projects/:id/cockpit", ({ params }) => {
    if (params.id === "p1") return HttpResponse.json(fullCockpit())
    const project = db.projects.find((p) => p.id === params.id)
    if (project) return HttpResponse.json(emptyCockpit(project.id ?? "", project.name ?? "", project.key ?? ""))
    return HttpResponse.json({ error: "project not found" }, { status: 404 })
  }),
]
