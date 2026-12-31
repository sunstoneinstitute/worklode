import type { components } from "@/api/schema"
import { db } from "./db"
import type { Investigation, MockDeliverable } from "./investigation"
import { me, nameOf } from "./people"

// The sign-offs people add to an investigation's deliverables beside the
// review flow's (WL-REQ-1607): who may add one, and who may withdraw it.

type Schemas = components["schemas"]
type Approval = Schemas["Approval"]
type Act = Schemas["ApprovalAct"]

const CLOSED = "this project is closed: only tasks that were still open can be finished or dropped"

/** What was withdrawn, newest first, by deliverable; a new example project starts without any */
const withdrawn = new WeakMap<MockDeliverable, Schemas["WithdrawnSignOff"][]>()

const crewOf = (inv: Investigation) => db.participants[inv.project] ?? []

function mayAdd(inv: Investigation): Act {
  if (inv.closed) return { allowed: false, reason: CLOSED }
  if (crewOf(inv).some((m) => m.actor === me())) return { allowed: true }
  return { allowed: false, reason: "only somebody on this project's Crew can change what it delivers and which sign-offs it needs; ask the project lead to add you" }
}

/** What a publish gate says about them */
export function byHandFacts(inv: Investigation, d: MockDeliverable) {
  return {
    flow_roles: [...new Set(inv.deliverables.flatMap((x) => x.lanes.map((l) => l.role)))].sort(),
    add_sign_off: mayAdd(inv),
    withdrawn: withdrawn.get(d) ?? [],
  }
}

/** Whether the viewer may withdraw it; undefined where nobody can */
export function mayWithdraw(inv: Investigation, d: MockDeliverable, a: Approval): Act | undefined {
  if (inv.closed || a.review_kind === "impact" || a.state === "approved" || d.lanes.some((l) => l.lane === a.lane)) return undefined
  if (a.created_by === me() || crewOf(inv).some((m) => m.lead && m.actor === me())) return { allowed: true }
  return { allowed: false, reason: `only ${nameOf(a.created_by ?? "")}, who asked for this sign-off, the project's lead or deputy, or an administrator can withdraw it` }
}

/** Whether a new version asks for it again: not once its sign-off was withdrawn after it was given */
export function stillAsked(d: MockDeliverable, a: Approval) {
  return !withdrawn.get(d)?.some((w) => w.lane === a.lane && (a.resolved_at ?? "") <= (w.withdrawn_at ?? ""))
}

export function withdraw(d: MockDeliverable, a: Approval, reason: string): Schemas["WithdrawnSignOff"] {
  const gone: Schemas["WithdrawnSignOff"] = {
    approval: a.id, entity_kind: "deliverable", entity_id: d.id, revision: a.subject_revision, lane: a.lane,
    required_role: a.required_role, required_actor: a.required_actor, requested_by: a.created_by,
    state: a.state, decided_by: a.resolving_actor, withdrawn_by: me(), withdrawn_at: new Date().toISOString(), reason,
  }
  d.approvals = d.approvals.filter((x) => x.review_kind === "impact" || x.lane !== a.lane || x.state === "approved")
  withdrawn.set(d, [gone, ...(withdrawn.get(d) ?? [])])
  return gone
}
