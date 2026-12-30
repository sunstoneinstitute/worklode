import { HttpResponse, delay, http } from "msw"
import type { components } from "@/api/schema"
import { db } from "../db"
import {
  Refusal,
  closeInvestigation,
  decideVersion,
  enterStage,
  findDeliverable,
  gate,
  investigations,
  listedDeliverable,
  projectStage,
  reportDeliverable,
  seedInvestigations,
  submitVersion,
} from "../investigation"
import type { Ok } from "../typed"

// An investigation's stages, versions, sign-offs and publish state
// (WL-REQ-1602, WL-REQ-1608). Every handler answers only for the example
// investigations and leaves any other project or approval to the next one.

type Schemas = components["schemas"]

const LATENCY_MS = import.meta.env.MODE === "test" ? 0 : 150

/** Runs an act and answers its refusal the way the server does */
export async function act(run: () => Response | Promise<Response>): Promise<Response> {
  await delay(LATENCY_MS)
  try {
    return await run()
  } catch (e) {
    if (e instanceof Refusal) return HttpResponse.json({ error: e.message }, { status: e.status })
    throw e
  }
}

const investigation = (id: unknown) => investigations.get(String(id))

const closedRefusal = () => HttpResponse.json({ error: "this project is closed: its Crew can no longer change" }, { status: 409 })

export const handlers = [
  http.get("/api/v1/projects/:id/stage", async ({ params }) => {
    await delay(LATENCY_MS)
    const inv = investigation(params.id)
    if (!inv) {
      if (!db.projects.some((p) => p.id === params.id)) return HttpResponse.json({ error: "not found" }, { status: 404 })
      const none: Ok<"/api/v1/projects/{id}/stage", "get"> = { project: String(params.id), seeded_by: "", stage: "", deliverables: [], history: [] }
      return HttpResponse.json(none)
    }
    const body: Ok<"/api/v1/projects/{id}/stage", "get"> = projectStage(inv)
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/projects/:id/stage", ({ params, request }) => {
    const inv = investigation(params.id)
    if (!inv) return
    return act(async () => {
      const input = (await request.json()) as Schemas["EnterStageInput"]
      enterStage(inv, input.stage ?? "", input.notes ?? "")
      const body: Ok<"/api/v1/projects/{id}/stage", "post"> = projectStage(inv)
      return HttpResponse.json(body)
    })
  }),

  http.post("/api/v1/projects/:id/close", ({ params, request }) => {
    const inv = investigation(params.id)
    if (!inv) return
    return act(async () => {
      const input = (await request.json()) as Schemas["CloseProjectInput"]
      closeInvestigation(inv, input.notes ?? "")
      delete db.leadHandoffs[inv.project]
      const body: Ok<"/api/v1/projects/{id}/close", "post"> = projectStage(inv)
      return HttpResponse.json(body)
    })
  }),

  http.get("/api/v1/projects/:id/deliverables", async ({ params }) => {
    const inv = investigation(params.id)
    if (!inv) return
    await delay(LATENCY_MS)
    const body: Ok<"/api/v1/projects/{id}/deliverables", "get"> = { deliverables: inv.deliverables.map((d) => listedDeliverable(inv, d)) }
    return HttpResponse.json(body)
  }),

  http.get("/api/v1/deliverables/:id/versions", async ({ params }) => {
    const found = findDeliverable(String(params.id))
    if (!found) return
    await delay(LATENCY_MS)
    const body: Ok<"/api/v1/deliverables/{id}/versions", "get"> = { versions: [...found.deliverable.versions].reverse() }
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/deliverables/:id/versions", ({ params, request }) => {
    const found = findDeliverable(String(params.id))
    if (!found) return
    return act(async () => {
      const version = submitVersion(found.inv, found.deliverable, (await request.json()) as Schemas["SubmitVersionInput"])
      return HttpResponse.json(version, { status: 201 })
    })
  }),

  http.get("/api/v1/deliverables/:id/publish-gate", ({ params, request }) => {
    const found = findDeliverable(String(params.id))
    if (!found) return
    return act(() => {
      const version = new URL(request.url).searchParams.get("version") ?? undefined
      const body: Ok<"/api/v1/deliverables/{id}/publish-gate", "get"> = gate(found.inv, found.deliverable, version)
      return HttpResponse.json(body)
    })
  }),

  http.post("/api/v1/deliverables/:id/report", ({ params, request }) => {
    const found = findDeliverable(String(params.id))
    if (!found) return
    return act(async () => {
      reportDeliverable(found.inv, found.deliverable, (await request.json()) as Schemas["ReportDeliverableInput"])
      const body: Ok<"/api/v1/deliverables/{id}/report", "post"> = listedDeliverable(found.inv, found.deliverable)
      return HttpResponse.json(body)
    })
  }),

  http.post("/api/v1/approvals/:id/decide", ({ params, request }) => {
    const row = versionApproval(String(params.id))
    if (!row) return
    return act(async () => {
      decideVersion(row.inv, row.deliverable, row.approval, (await request.json()) as Schemas["DecideApprovalInput"])
      const body: Ok<"/api/v1/approvals/{id}/decide", "post"> = row.approval
      return HttpResponse.json(body)
    })
  }),

  http.post("/api/v1/approvals/:id/note", ({ params, request }) => {
    const row = versionApproval(String(params.id))
    if (!row) return
    return act(async () => {
      if (row.inv.closed) throw new Refusal(409, "this project is closed: nothing more can be changed")
      const input = (await request.json()) as Schemas["ApprovalNoteInput"]
      if (!input.note?.trim()) throw new Refusal(422, "write what the change means first")
      row.approval.note = input.note
      const body: Ok<"/api/v1/approvals/{id}/note", "post"> = row.approval
      return HttpResponse.json(body)
    })
  }),

  // A closed project's Crew no longer changes; an open one's goes on to the shared handlers
  http.post("/api/v1/projects/:id/participants", ({ params }) => (investigation(params.id)?.closed ? closedRefusal() : undefined)),
  http.delete("/api/v1/projects/:id/participants/:actor", ({ params }) => (investigation(params.id)?.closed ? closedRefusal() : undefined)),
  http.post("/api/v1/projects/:id/lead-handoff", ({ params }) => (investigation(params.id)?.closed ? closedRefusal() : undefined)),
]

function versionApproval(id: string) {
  for (const inv of investigations.values()) {
    for (const deliverable of inv.deliverables) {
      const approval = deliverable.approvals.find((a) => String(a.id) === id)
      if (approval) return { inv, deliverable, approval }
    }
  }
  return undefined
}

/**
 * The example investigation, mid-way: in Report, with one approval in doubt.
 * Every list of projects shows it, so a test that wants it asks for it.
 */
export function seedExampleProject() {
  seedInvestigations()
  db.projects.push({
    id: "pfas", key: "PFAS", name: "Forever chemicals in Norwegian tap water", horizon: "bounded", repos: [],
    approval_flow_name: "story", approval_flow_rev: "2",
  })
  db.participants.pfas = [
    { actor: "ingerid", display_name: "Ingerid Solheim", roles: ["data-scientist"], lead: true },
    { actor: "tomas", display_name: "Tomas Lind", roles: ["reporter"], lead: false },
    { actor: "anaya", display_name: "Anaya Rao", roles: ["science-lead"], lead: false },
    { actor: "marit", display_name: "Marit Holt", roles: ["editor"], lead: false },
    { actor: "jonas", display_name: "Jonas Berg", roles: ["domain-expert"], lead: false },
    { actor: "liv", display_name: "Liv Dahl", roles: ["data-scientist"], lead: false },
  ]
  db.summaries.pfas = { past_due: [], awaiting_review: [], workloads: [] }
  db.tasks.push({ id: "PFAS-1", project: "pfas", title: "Ask the last three waterworks for their numbers", state: "in_progress", priority: "medium", assignee: "ingerid", due: "" })
}

export function reset() {
  investigations.clear()
  if (import.meta.env.MODE !== "test") seedExampleProject()
}

reset()
