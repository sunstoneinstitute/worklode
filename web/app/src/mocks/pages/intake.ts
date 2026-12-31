import { HttpResponse, delay, http } from "msw"
import type { components } from "@/api/schema"
import { withDecision } from "../as-read"
import {
  type Candidate,
  answerGate1,
  answerGate2,
  assign,
  candidateOfIdea,
  candidates,
  changeProposal,
  closeCandidate,
  decideEditorial,
  mustBeWritable,
  parkCandidate,
  recordFact,
  recordLitmus,
  recordResearch,
  seedCandidates,
  share,
  startSelection,
  stepOf,
  toCandidate,
  toRow,
} from "../candidates"
import { db } from "../db"
import { Refusal } from "../investigation"
import { me, seedPeople } from "../people"
import type { Ok } from "../typed"
import { act } from "./stage"

// Intake (WL-REQ-1609): every shared idea's dossier, its gates and its two
// editorial sign-offs. The findings, source and idea routes are the shared
// handlers' own; the ones here only add what a recorded fact does to the
// dossier's version.

type Schemas = components["schemas"]

/** Runs an act on one candidate and answers with where it stands now */
function gateAct(path: "selection" | "gate1" | "gate2" | "park" | "close", run: (c: Candidate, input: never) => void) {
  return http.post(`/api/v1/intake/:id/${path}`, ({ params, request }) =>
    act(async () => {
      const c = byTask(params.id)
      run(c, (await request.json().catch(() => ({}))) as never)
      return HttpResponse.json(toCandidate(c))
    }),
  )
}

function byTask(id: unknown) {
  const c = candidates.get(String(id))
  if (!c) throw new Refusal(404, "not found")
  return c
}

export const handlers = [
  http.get("/api/v1/intake", async ({ request }) => {
    await delay(import.meta.env.MODE === "test" ? 0 : 150)
    for (const i of db.ideas) candidateOfIdea(i.id ?? "")
    const ended = new URL(request.url).searchParams.get("ended") === "true"
    const listed = [...candidates.values()].filter((c) => db.ideas.some((i) => i.id === c.idea) && (stepOf(c) === "done") === ended)
    const body: Ok<"/api/v1/intake", "get"> = { candidates: listed.map(toRow) }
    return HttpResponse.json(body)
  }),

  http.get("/api/v1/intake/:id", ({ params }) =>
    act(() => {
      for (const i of db.ideas) candidateOfIdea(i.id ?? "")
      const body: Ok<"/api/v1/intake/{id}", "get"> = toCandidate(byTask(params.id))
      return HttpResponse.json(body)
    }),
  ),

  gateAct("selection", (c) => startSelection(c)),
  gateAct("gate1", (c, input: Schemas["Gate1Input"]) => answerGate1(c, input)),
  gateAct("gate2", (c, input: Schemas["Gate2Input"]) => answerGate2(c, input)),
  gateAct("park", (c, input: Schemas["ParkIntakeInput"]) => parkCandidate(c, input.reason ?? "")),
  gateAct("close", (c, input: Schemas["CloseIntakeInput"]) => closeCandidate(c, input.reason ?? "")),

  http.put("/api/v1/intake/:id/proposal", ({ params, request }) =>
    act(async () => {
      const c = byTask(params.id)
      changeProposal(c, (await request.json()) as Schemas["LaunchProposal"])
      return HttpResponse.json(toCandidate(c))
    }),
  ),

  http.post("/api/v1/tasks/:id/assign", ({ params, request }) => {
    const c = candidates.get(String(params.id))
    if (!c) return
    return act(async () => {
      assign(c, ((await request.json()) as Schemas["AssignInput"]).assignee ?? "")
      return HttpResponse.json(c.task)
    })
  }),

  http.get("/api/v1/approvals/:id", ({ params }) => {
    const approval = [...candidates.values()].flatMap((c) => c.approvals).find((a) => String(a.id) === params.id)
    if (!approval) return
    const body: Ok<"/api/v1/approvals/{id}", "get"> = { ...withDecision(approval), governed: [], history: [] }
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/approvals/:id/decide", ({ params, request }) => {
    for (const c of candidates.values()) {
      const approval = c.approvals.find((a) => String(a.id) === params.id)
      if (!approval) continue
      return act(async () => {
        const promoted_to = decideEditorial(c, approval, (await request.json()) as Schemas["DecideApprovalInput"])
        const body: Ok<"/api/v1/approvals/{id}/decide", "post"> = { ...withDecision(approval), promoted_to }
        return HttpResponse.json(body)
      })
    }
  }),

  http.post("/api/v1/ideas/:id/share", ({ params }) => {
    const found = db.ideas.find((i) => i.id === params.id)
    if (!found || found.author !== me() || !db.intakeConfigured) return
    return act(() => {
      if (!candidateOfIdea(found.id ?? "")) share(found)
      return HttpResponse.json(found)
    })
  }),

  http.post("/api/v1/ideas/:id/litmus-tests", ({ params, request }) => {
    const c = candidateOfIdea(String(params.id))
    if (!c) return
    return act(async () => HttpResponse.json(recordLitmus(c, (await request.json()) as Schemas["CreateLitmusTestInput"]), { status: 201 }))
  }),

  http.put("/api/v1/ideas/:id/pre-research", ({ params, request }) => {
    const c = candidateOfIdea(String(params.id))
    if (!c) return
    return act(async () => {
      const findings = ((await request.json()) as Schemas["PutPreResearchInput"]).findings ?? []
      recordResearch(c, findings)
      return HttpResponse.json(db.preResearch[c.idea])
    })
  }),

  // An edit or a source is a fact on the dossier. The shared handler still
  // does the write, after this one has said whether it may.
  http.patch("/api/v1/ideas/:id", ({ params }) => factOn(candidateOfIdea(String(params.id)), "idea.updated", params.id)),
  http.post("/api/v1/ideas/:id/sources", async ({ params, request }) => {
    const c = candidateOfIdea(String(params.id))
    if (!c) return
    const input = (await request.clone().json()) as Schemas["CreateProjectDocumentInput"]
    if (!input.name?.trim() && !input.url?.trim()) return HttpResponse.json({ error: "Give this source a title or an address." }, { status: 422 })
    return factOn(c, "document.registered")
  }),
  http.patch("/api/v1/documents/:id", ({ params }) => factOn(candidateOfSource(params.id), "document.updated")),
  http.delete("/api/v1/documents/:id", ({ params }) => factOn(candidateOfSource(params.id), "document.removed")),

  http.delete("/api/v1/ideas/:id", ({ params }) => {
    const c = candidateOfIdea(String(params.id))
    const found = db.ideas.find((i) => i.id === params.id)
    if (!c || !found) return
    return act(() => {
      if (c.stage !== "idea") throw new Refusal(409, "Selection has started: the idea and what was learned about it are kept. It can be stopped at Gate 2.")
      if (![found.author, c.task.assignee].includes(me())) throw new Refusal(403, "only the author or the person who adopted the idea can delete it")
      db.ideas.splice(db.ideas.indexOf(found), 1)
      candidates.delete(c.task.id ?? "")
      return new HttpResponse(null, { status: 204 })
    })
  }),
]

function candidateOfSource(document: unknown) {
  const found = db.documents.find((d) => d.id === document)
  return found?.idea ? candidateOfIdea(found.idea) : undefined
}

function factOn(c: Candidate | undefined, type: string, ideaId?: unknown) {
  if (!c) return
  // Someone else's pitch: the shared handler refuses it, so nothing is recorded
  if (ideaId && db.ideas.find((i) => i.id === ideaId)?.author !== me()) return
  try {
    mustBeWritable(c)
  } catch (e) {
    if (e instanceof Refusal) return HttpResponse.json({ error: e.message, fields: e.fields, changed: e.changed }, { status: e.status })
    throw e
  }
  recordFact(c, type)
}

export function reset() {
  seedPeople()
  seedCandidates()
}

reset()
