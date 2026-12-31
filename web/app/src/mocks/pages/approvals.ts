import { HttpResponse, http } from "msw"
import type { components } from "@/api/schema"
import { refuseChanged, shaOf } from "../as-read"
import { db } from "../db"
import type { Ok } from "../typed"

type Detail = Ok<"/api/v1/approvals/{id}", "get">

const sha = "27cf0e6d351be57e83ee3ed304825b0fefaedd47"

/** The fields every row has; each row says what is particular to it */
function row(id: number, fields: Partial<Detail>): Detail {
  return {
    id,
    entity_ref: fields.entity_id,
    state: "awaiting",
    review_kind: "review",
    lane: "",
    subject_revision: "1",
    created_at: `2026-10-0${id}T09:00:00Z`,
    project: "p1",
    project_name: "Worklode",
    decide: { allowed: true },
    governed: [],
    history: [],
    text_sha256: fields.entity_kind === "doc" ? `sha of ${fields.title}` : undefined,
    ...fields,
  }
}

function seed(): Detail[] {
  return [
    row(1, {
      entity_kind: "doc", entity_id: "doc:1", entity_ref: "WL-SPEC-3", title: "Launch plan", url: "/projects/p1/spec/3", lane: "actor-1",
      required_actor: "actor-1", required_actor_name: "Mona Reviewer", waiting_on: "you", created_by: "stig", created_by_name: "Stig Bakken",
    }),
    row(2, {
      entity_kind: "pr", entity_id: "acme/site#7", title: "Let the legend wrap", url: "https://github.com/acme/site/pull/7", task: "WL-1",
      subject_revision: sha, author: "stigsb", waiting_on: "nobody",
      compare_url: `https://github.com/acme/site/compare/aaa111...${sha}`,
      governed: [{ kind: "doc", id: "doc:1", ref: "WL-SPEC-3", revision: "3", title: "Launch plan", url: "/projects/p1/spec/3" }, { kind: "pr", id: "acme/gone#1", ref: "acme/gone#1", revision: "abc" }],
    }),
    row(3, {
      entity_kind: "deliverable", entity_id: "WL-DEL-1", title: "Launch report", url: "/projects/p1/deliverables", lane: "report/editor",
      required_role: "editors", subject_revision: "draft 4", waiting_on: "someone_else",
      decide: { allowed: false, reason: "deciding this approval needs a role you do not hold" },
    }),
    row(4, {
      entity_kind: "deliverable", entity_id: "DP-DEL-1", title: "Glacier dataset", url: "/projects/p2/deliverables", project: "p2", project_name: "Data platform",
      subject_revision: "", waiting_on: "someone_else", required_actor: "ada", required_actor_name: "Ada Lovelace",
      decide: { allowed: false, reason: "no version has been chosen for review yet" },
    }),
    row(5, {
      entity_kind: "pr", entity_id: "acme/site#8", title: "Read the new column", url: "https://github.com/acme/site/pull/8", task: "WL-2", review_kind: "impact",
      subject_revision: `${sha}+acme/pipeline#12@068c7fc0`, reviewed_revision: sha, waiting_on: "nobody",
      upstream: { kind: "pr", id: "acme/pipeline#12", ref: "acme/pipeline#12", revision: "068c7fc0", title: "Rename the column", url: "https://github.com/acme/pipeline/pull/12" },
      note: "The column is ignored here.\nLook at the header.", write_note: { allowed: true },
    }),
    // The viewer's own document, in a project whose flow leaves it to its author
    row(6, {
      entity_kind: "doc", entity_id: "doc:4", entity_ref: "DP-SPEC-1", title: "Glacier schema", url: "/projects/p2/spec/1", project: "p2", project_name: "Data platform",
      doc: { kind: "spec", status: "draft", owner: { id: "stig", name: "Stig Bakken" } }, waiting_on: "you", decide: { allowed: true, self_review: true }, flow_name: "solo", flow_rev: "1",
    }),
    row(7, {
      entity_kind: "doc", entity_id: "doc:2", entity_ref: "WL-SPEC-4", title: "Icon set", url: "/projects/p1/spec/4", state: "approved", subject_revision: "2",
      resolved_at: "2026-10-09T14:00:00Z", resolving_actor: "ada", resolving_actor_name: "Ada Lovelace", decision_source: "github",
      exception_authorized_by: "ada", exception_authorized_by_name: "Ada Lovelace", flow_name: "solo", flow_rev: "1",
      decide: { allowed: false, reason: "this approval has already been decided" },
    }),
    row(8, {
      entity_kind: "doc", entity_id: "doc:2", entity_ref: "WL-SPEC-4", title: "Icon set", url: "/projects/p1/spec/4", state: "changes_requested", subject_revision: "1", lane: "stig",
      resolved_at: "2026-10-08T14:00:00Z", resolving_actor: "stig", resolving_actor_name: "Stig Bakken", decision_source: "web",
      decision_note: "Two icons mean the same thing.\nPick one.", required_actor: "stig", required_actor_name: "Stig Bakken",
      decide: { allowed: false, reason: "you authored this change, so you cannot decide it" },
    }),
  ]
}

/** The mock's own approvals; a test changes them and reads them back */
export const approvals = { rows: seed() }

export function reset() {
  approvals.rows = seed()
}

function find(id: unknown) {
  return approvals.rows.find((a) => String(a.id) === id)
}

const isOpen = (a: Detail) => a.state === "awaiting" || a.state === "changes_requested"
const refuse = (error: string, status: number) => HttpResponse.json({ error }, { status })

/** The hash of the decision that stands on a review, which the next decision sends back; nothing for the kinds the server does not check */
const stands = (a: Detail) => (a.entity_kind === "deliverable" || a.review_kind === "impact" ? undefined : shaOf([a.state, a.resolving_actor_name, a.decision_note]))
const DID: Record<string, string> = { changes_requested: "asked for changes to", approved: "approved", rejected: "rejected" }
const sent = (a: Detail): Detail => ({ ...a, decision_sha256: isOpen(a) ? stands(a) : undefined })

export const handlers = [
  http.get("/api/v1/approvals", ({ request }) => {
    const query = new URL(request.url).searchParams
    const state = query.get("state") || "awaiting"
    const project = query.get("project")
    const body: Ok<"/api/v1/approvals", "get"> = { approvals: approvals.rows.filter((a) => a.state === state && (!project || a.project === project)).map(sent) }
    return HttpResponse.json(body)
  }),

  http.get("/api/v1/approvals/:id", ({ params }) => {
    const found = find(params.id)
    if (!found) return refuse("not found", 404)
    const body: Detail = { ...sent(found), history: approvals.rows.filter((a) => a.entity_id === found.entity_id).reverse() }
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/approvals/:id/decide", async ({ params, request }) => {
    const { verdict, note, revision, text_sha256, decision_sha256 } = (await request.clone().json()) as components["schemas"]["DecideApprovalInput"]
    const found = find(params.id)
    if (!found) return undefined // a document page's mock may hold it
    const state = verdict === "approve" ? "approved" : verdict === "reject" ? "rejected" : "changes_requested"
    if (decision_sha256 !== stands(found)) {
      const own = found.resolving_actor === db.me.id
      // Sent again after the answer got lost: it is done
      if (own && found.state === state && (found.decision_note ?? "") === (note ?? "").trim()) return HttpResponse.json<Ok<"/api/v1/approvals/{id}/decide", "post">>(found)
      const said = found.decision_note ? `: “${found.decision_note}”` : ""
      return refuseChanged("recorded", found.entity_ref!, `${own ? "you already" : found.resolving_actor_name} ${DID[found.state!]} ${found.entity_ref}${own ? "" : " after you read it"}${said}`)
    }
    if (!isOpen(found)) return refuse("this approval has already been decided", 409)
    if (!revision) return refuse("say which version you are deciding on", 422)
    if (revision !== found.subject_revision) return refuseChanged("decided", found.entity_ref!, found.entity_kind === "pr" ? `${found.entity_ref} got new commits after you read it` : "the version under review changed after you read it")
    if (text_sha256 !== found.text_sha256) return refuseChanged("decided", found.entity_ref!)
    if (verdict !== "approve" && !note?.trim()) return refuse("say why in a note: the author needs it to know what to do next", 422)
    found.state = state
    found.waiting_on = undefined
    found.decision_note = note
    found.resolving_actor = db.me.id
    found.resolving_actor_name = "Mona Reviewer"
    found.resolved_at = "2026-10-20T10:00:00Z"
    found.decision_source = "web"
    const body: Ok<"/api/v1/approvals/{id}/decide", "post"> = found
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/approvals/:id/note", async ({ params, request }) => {
    const { note } = (await request.json()) as components["schemas"]["ApprovalNoteInput"]
    const found = find(params.id)
    if (!found) return refuse("not found", 404)
    if (!note?.trim()) return refuse("an impact note needs text", 422)
    found.note = note
    const body: Ok<"/api/v1/approvals/{id}/note", "post"> = found
    return HttpResponse.json(body)
  }),
]
