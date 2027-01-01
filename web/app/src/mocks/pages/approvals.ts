import { HttpResponse, http } from "msw"
import type { components } from "@/api/schema"
import { decidedSince, isOpen, isRepeated, refuseChanged, withDecision } from "../as-read"
import { NOTE_CHANGED, investigationApproval, investigations, noteSha, noteUnseen } from "../investigation"
import { me } from "../people"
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
      subject_revision: `${sha}+acme/pipeline#12@068c7fc0`, reviewed_revision: sha, waiting_on: "you",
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

/** The row as the server gives it: an open one with the decision that stands on it, an impact review with the hash of its note */
const shown = (a: Detail): Detail => ({ ...withDecision(a), note_sha256: a.review_kind === "impact" ? noteSha(a) : undefined })
const refuse = (error: string, status: number) => HttpResponse.json({ error }, { status })

export const handlers = [
  http.get("/api/v1/approvals", ({ request }) => {
    const query = new URL(request.url).searchParams
    const state = query.get("state") || "awaiting"
    const project = query.get("project")
    if (investigations.has(project ?? "")) return // signoffsbyhand.ts
    const body: Ok<"/api/v1/approvals", "get"> = { approvals: approvals.rows.filter((a) => (state === "all" || a.state === state) && (!project || a.project === project)).map(shown) }
    return HttpResponse.json(body)
  }),

  http.get("/api/v1/approvals/:id", ({ params }) => {
    const found = find(params.id)
    if (!found && investigationApproval(String(params.id))) return
    if (!found) return refuse("not found", 404)
    const body: Detail = { ...shown(found), history: approvals.rows.filter((a) => a.entity_id === found.entity_id).reverse() }
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/approvals/:id/decide", async ({ params, request }) => {
    const input = (await request.clone().json()) as components["schemas"]["DecideApprovalInput"]
    const { verdict, note, revision, text_sha256, note_sha256 } = input
    const found = find(params.id)
    if (!found) return // the sign-offs of intake.ts and stage.ts, and a document's
    const name = found.entity_kind === "deliverable" ? found.title! : found.entity_ref!
    if (isRepeated(found, input)) return HttpResponse.json<Ok<"/api/v1/approvals/{id}/decide", "post">>(found)
    const since = decidedSince(found, input, name)
    if (since) return refuseChanged("recorded", found.entity_ref!, since)
    if (!isOpen(found)) return refuse("this approval has already been decided", 409)
    if (!revision) return refuse("say which version you are deciding on", 422)
    if (revision !== found.subject_revision) return refuseChanged("decided", found.entity_ref!, found.entity_kind === "pr" ? `${found.entity_ref} got new commits after you read it` : "the version under review changed after you read it")
    if (text_sha256 !== found.text_sha256) return refuseChanged("decided", found.entity_ref!)
    if (note_sha256 !== shown(found).note_sha256) return refuseChanged("decided", found.entity_id!, NOTE_CHANGED)
    if (verdict !== "approve" && !note?.trim()) return refuse("say why in a note: the author needs it to know what to do next", 422)
    found.state = verdict === "approve" ? "approved" : verdict === "reject" ? "rejected" : "changes_requested"
    found.waiting_on = undefined
    found.decision_note = note
    found.resolving_actor = me()
    found.resolving_actor_name = "Mona Reviewer"
    found.resolved_at = "2026-10-20T10:00:00Z"
    found.decision_source = "web"
    const body: Ok<"/api/v1/approvals/{id}/decide", "post"> = found
    return HttpResponse.json(body)
  }),

  http.post("/api/v1/approvals/:id/note", async ({ params, request }) => {
    const found = find(params.id)
    if (!found) return
    const input = (await request.json()) as components["schemas"]["ApprovalNoteInput"]
    const unseen = noteUnseen(found, input)
    if (unseen) return HttpResponse.json({ error: unseen, changed: found.entity_id }, { status: 409 })
    if (!input.note?.trim()) return refuse("an impact note needs text", 422)
    found.note = input.note
    const body: Ok<"/api/v1/approvals/{id}/note", "post"> = found
    return HttpResponse.json(body)
  }),
]
