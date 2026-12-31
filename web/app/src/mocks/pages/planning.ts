import { HttpResponse, http } from "msw"
import type { components } from "@/api/schema"
import type { Deliverable, Milestone } from "@/api/planning"
import { asBlocks } from "../handlers"
import { investigations } from "../investigation"
import type { Ok } from "../typed"

export const REPORT_STATES = ["published", "updated", "deprecated", "removed", "failed"]

function seed(): { milestones: Milestone[]; tasks: Record<string, components["schemas"]["Task"][]>; references: Record<string, string[]>; deliverables: Deliverable[] } {
  return {
    milestones: [
      { id: "WL-MILE-1", project: "p1", title: "Internal review", position: 1, progress: { tasks_closed: 1, tasks_total: 2, deliverables_live: 1, deliverables_total: 1 } },
      { id: "WL-MILE-2", project: "p1", title: "Publication", position: 2, progress: { tasks_closed: 0, tasks_total: 0, deliverables_live: 0, deliverables_total: 0 } },
    ],
    tasks: {
      "WL-MILE-1": [
        { id: "WL-1", project: "p1", title: "Draft launch copy", state: "in_progress", assignee: "stig" },
        { id: "WL-7", project: "p1", title: "Check the figures", state: "merged", assignee: "" },
      ],
    },
    references: { "WL-MILE-1": ["DP-DEL-1"] },
    deliverables: [
      {
        id: "WL-DEL-1",
        project: "p1",
        milestone: "WL-MILE-1",
        name: "Casualty datapackage",
        description: "Verified records.\nOne row per event.",
        artifact: "bigquery://proj.releases.casualties",
        url: "https://example.org/casualties",
        created_by: "stig",
        created_at: "2026-10-01T09:00:00Z",
        reported_state: "published",
        reported_at: "2026-10-05T10:00:00Z",
        reported_provenance: "observed",
      },
      { id: "WL-DEL-2", project: "p1", name: "Launch report", label: "worklode.deliverable=WL/launch-report", created_at: "2026-10-02T09:00:00Z" },
      { id: "DP-DEL-1", project: "p2", name: "Glacier table", created_by: "ada", created_at: "2026-10-03T09:00:00Z" },
    ],
  }
}

export let planning = seed()

export function reset() {
  planning = seed()
}

const PROJECTS = ["p1", "p2"]

export const handlers = [
  http.post("/api/v1/projects/:id/preview", async ({ request }) => {
    const { body: text } = (await request.clone().json()) as components["schemas"]["PreviewBodyInput"]
    const body: Ok<"/api/v1/projects/{id}/preview", "post"> = await asBlocks(new Request(`${request.url}?as=blocks`), text ?? "")
    return HttpResponse.json(body)
  }),

  http.get("/api/v1/projects/:id/deliverables", ({ params }) => {
    if (investigations.has(String(params.id))) return // stage.ts
    if (!PROJECTS.includes(String(params.id))) return HttpResponse.json({ error: "not found" }, { status: 404 })
    const body: Ok<"/api/v1/projects/{id}/deliverables", "get"> = {
      deliverables: planning.deliverables.filter((d) => d.project === params.id),
      report_states: REPORT_STATES,
    }
    return HttpResponse.json(body)
  }),

  http.get("/api/v1/projects/:id/milestones", ({ params, request }) => {
    if (!PROJECTS.includes(String(params.id)) && !investigations.has(String(params.id))) return HttpResponse.json({ error: "not found" }, { status: 404 })
    const milestones = planning.milestones.filter((m) => m.project === params.id)
    const full = new URL(request.url).searchParams.get("children") === "true"
    const body: Ok<"/api/v1/projects/{id}/milestones", "get"> = full
      ? {
          milestones: milestones.map((m) => ({
            ...m,
            children: {
              tasks: planning.tasks[m.id ?? ""] ?? [],
              deliverables: planning.deliverables.filter((d) => d.milestone === m.id),
              references: planning.deliverables.filter((d) => planning.references[m.id ?? ""]?.includes(d.id ?? "")),
            },
          })),
          report_states: REPORT_STATES,
        }
      : { milestones }
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/projects/:id/deliverables", async ({ params, request }) => {
    const input = (await request.json()) as components["schemas"]["CreateDeliverableInput"]
    if (input.artifact && input.label) {
      const message = "Declare an artifact address or a label, not both."
      return HttpResponse.json({ error: `artifact: ${message}`, fields: { artifact: message } }, { status: 422 })
    }
    const { label, ...rest } = input
    const body: Deliverable = {
      ...rest,
      id: `WL-DEL-${planning.deliverables.length + 1}`,
      project: String(params.id),
      label: label ? `worklode.deliverable=WL/${input.name?.toLowerCase().replaceAll(" ", "-")}` : "",
      created_by: "stig",
      created_at: "2026-10-06T09:00:00Z",
    }
    planning.deliverables.push(body)
    return HttpResponse.json(body, { status: 201 })
  }),

  http.post("/api/v1/deliverables/:id/report", async ({ params, request }) => {
    const row = planning.deliverables.find((d) => d.id === params.id)
    if (!row) return // an investigation's deliverable, in stage.ts
    const { state } = (await request.json()) as components["schemas"]["ReportDeliverableInput"]
    Object.assign(row, { reported_state: state, reported_at: "2026-10-06T10:00:00Z", reported_provenance: "user_reported" })
    return HttpResponse.json(row)
  }),

  http.post("/api/v1/references", async ({ request }) => {
    const { from = "", to = "" } = (await request.json()) as components["schemas"]["EntityEdge"]
    const refuse = (status: number, message: string) => HttpResponse.json({ error: `to: ${message}`, fields: { to: message } }, { status })
    if (!to) return refuse(422, "A deliverable id is required.")
    if (!planning.deliverables.some((d) => d.id === to)) return refuse(404, "No deliverable with that id. Check the id, or declare it first.")
    if (planning.references[from]?.includes(to)) return refuse(409, "This milestone already references that deliverable.")
    planning.references[from] = [...(planning.references[from] ?? []), to]
    return HttpResponse.json({ from, to }, { status: 201 })
  }),
]
