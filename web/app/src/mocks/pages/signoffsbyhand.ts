import { HttpResponse, http } from "msw"
import type { components } from "@/api/schema"
import { withDecision } from "../as-read"
import { db } from "../db"
import { type Approval, type Investigation, type MockDeliverable, Refusal, current, findDeliverable, investigationApproval, investigations, newApproval, noteSha } from "../investigation"
import { me, nameOf } from "../people"
import { askedFor, byHandFacts, mayWithdraw, withdraw } from "../signoffsbyhand"
import type { Ok } from "../typed"
import { act } from "./stage"

// The approvals of the example investigations as the approval pages read them,
// and the sign-offs people add and withdraw by hand (WL-REQ-1607). Any other
// approval is approvals.ts's.

type Schemas = components["schemas"]

function detail(inv: Investigation, d: MockDeliverable, a: Approval): Ok<"/api/v1/approvals/{id}", "get"> {
  const project = db.projects.find((p) => p.id === inv.project)
  return {
    ...withDecision(a),
    entity_ref: d.id,
    title: d.name,
    url: `/projects/${inv.project}/deliverables`,
    project: inv.project,
    project_name: project?.name,
    created_by_name: a.created_by ? nameOf(a.created_by) : "",
    required_actor_name: a.required_actor ? nameOf(a.required_actor) : null,
    resolving_actor_name: a.resolving_actor ? nameOf(a.resolving_actor) : "",
    withdraw: mayWithdraw(inv, d, a),
    note_sha256: a.review_kind === "impact" ? noteSha(a) : undefined,
    governed: [],
    history: d.approvals,
  }
}

export const handlers = [
  http.get("/api/v1/approvals", ({ request }) => {
    const query = new URL(request.url).searchParams
    const inv = investigations.get(query.get("project") ?? "")
    if (!inv) return
    const state = query.get("state") || "awaiting"
    const rows = inv.deliverables.flatMap((d) => d.approvals.map((a) => detail(inv, d, a))).filter((a) => state === "all" || a.state === state)
    const body: Ok<"/api/v1/approvals", "get"> = { approvals: rows }
    return HttpResponse.json(body)
  }),

  http.get("/api/v1/approvals/:id", ({ params }) => {
    const row = investigationApproval(String(params.id))
    if (!row) return
    return HttpResponse.json(detail(row.inv, row.deliverable, row.approval))
  }),

  http.post("/api/v1/approvals", async ({ request }) => {
    const input = (await request.json()) as Schemas["RequireApprovalInput"]
    const found = findDeliverable(input.entity_id ?? "")
    if (!found) return
    return act(() => {
      const { inv, deliverable } = found
      const may = byHandFacts(inv, deliverable).add_sign_off
      if (!may.allowed) throw new Refusal(inv.closed ? 409 : 403, may.reason ?? "")
      const revision = current(deliverable)?.revision ?? ""
      const asked = askedFor(deliverable, revision, input)
      if ("there" in asked) return HttpResponse.json(asked.there)
      const added = newApproval({
        entity_kind: "deliverable", entity_id: deliverable.id, lane: asked.lane, subject_revision: revision,
        required_role: input.role ?? null, required_actor: input.actor ?? null, created_by: me(),
      })
      deliverable.approvals.push(added)
      return HttpResponse.json(added, { status: 201 })
    })
  }),

  http.post("/api/v1/approvals/:id/withdraw", ({ params, request }) => {
    const row = investigationApproval(String(params.id))
    if (!row) return
    return act(async () => {
      const { reason } = (await request.json()) as Schemas["WithdrawApprovalInput"]
      const may = mayWithdraw(row.inv, row.deliverable, row.approval)
      if (!may) throw new Refusal(409, "the review flow asks for this sign-off, so nobody can withdraw it")
      if (!may.allowed) throw new Refusal(row.approval.state === "awaiting" ? 403 : 409, may.reason ?? "")
      if (!reason?.trim()) throw new Refusal(422, "Say why this sign-off is no longer needed.")
      const body: Ok<"/api/v1/approvals/{id}/withdraw", "post"> = withdraw(row.deliverable, row.approval, reason.trim())
      return HttpResponse.json(body)
    })
  }),
]
