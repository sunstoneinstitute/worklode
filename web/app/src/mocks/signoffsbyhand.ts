import type { components } from "@/api/schema"
import { laneName } from "@/lib/signoffs"
import { takeAway } from "./as-read"
import { db } from "./db"
import { type Investigation, type MockDeliverable, Refusal } from "./investigation"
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

const asks = (a: Pick<Approval, "required_role" | "required_actor">) => a.required_role || a.required_actor || ""

/** Whether two are one sign-off, on two versions: without a name they are when they ask the same role or person */
function same(a: Pick<Approval, "lane" | "required_role" | "required_actor">, b: Pick<Approval, "lane" | "required_role" | "required_actor">) {
  return a.lane === b.lane && (!!laneName(a.lane) || asks(a) === asks(b))
}

/** The sign-off a request gets: one that is there already, or the lane of a new one (WL-REQ-1607) */
export function askedFor(d: MockDeliverable, revision: string, input: Schemas["RequireApprovalInput"]): { there: Approval } | { lane: string } {
  const rows = d.approvals.filter((a) => a.review_kind !== "impact" && !d.lanes.some((l) => l.lane === a.lane))
  const who = input.role || input.actor || ""
  if (input.lane) {
    const there = rows.find((a) => a.lane === input.lane && a.subject_revision === revision)
    if (there && who && asks(there) !== who) {
      const asked = there.required_role ? `the ${there.required_role.replaceAll("-", " ")}` : there.required_actor ? nameOf(there.required_actor) : "nobody in particular"
      throw new Refusal(409, `this version already has a sign-off called “${input.lane}”, asked of ${asked}: choose another name for yours`)
    }
    return there ? { there } : { lane: input.lane }
  }
  const unnamed = rows.filter((a) => !laneName(a.lane))
  const there = unnamed.find((a) => asks(a) === who && a.subject_revision === revision)
  if (there) return { there }
  const lane = unnamed.find((a) => asks(a) === who)?.lane ?? ""
  if (lane || !unnamed.some((a) => !a.lane && asks(a) !== who)) return { lane }
  return { lane: `by-hand/${input.role ? `role:${input.role}` : input.actor ? `person:${input.actor}` : "anybody"}` }
}

/** Whether the viewer may withdraw it; undefined where nobody can */
export function mayWithdraw(inv: Investigation, d: MockDeliverable, a: Approval): Act | undefined {
  if (inv.closed || a.review_kind === "impact" || a.state === "approved" || d.lanes.some((l) => l.lane === a.lane)) return undefined
  if (d.approvals.some((x) => x.review_kind !== "impact" && same(x, a) && (x.id ?? 0) > (a.id ?? 0))) return undefined
  if (a.state !== "awaiting") {
    const answer = a.state === "changes_requested" ? "changes were asked for" : "this sign-off was turned down"
    return { allowed: false, reason: `${answer}, and that stays with this version. Submit a new version: it asks for this sign-off again, and there you can withdraw it until somebody answers.` }
  }
  if (a.created_by === me() || crewOf(inv).some((m) => m.lead && m.actor === me())) return { allowed: true }
  return { allowed: false, reason: `only ${nameOf(a.created_by ?? "")}, who asked for this sign-off, the project's lead or deputy, or an administrator can withdraw it` }
}

/** Whether a new version asks for it again: not once its sign-off was withdrawn after it was answered */
export function stillAsked(d: MockDeliverable, a: Approval) {
  return a.state === "awaiting" || !withdrawn.get(d)?.some((w) => same(w, a) && (a.resolved_at ?? "") <= (w.withdrawn_at ?? ""))
}

export function withdraw(d: MockDeliverable, a: Approval, reason: string): Schemas["WithdrawnSignOff"] {
  const gone: Schemas["WithdrawnSignOff"] = {
    approval: a.id, entity_kind: "deliverable", entity_id: d.id, revision: a.subject_revision, lane: a.lane,
    required_role: a.required_role, required_actor: a.required_actor, requested_by: a.created_by,
    state: a.state, decided_by: a.resolving_actor, withdrawn_by: me(), withdrawn_at: new Date().toISOString(), reason,
  }
  const rows = d.approvals.filter((x) => x.review_kind !== "impact" && same(x, a) && x.state === "awaiting")
  for (const x of rows) takeAway(x, d.name, { by: me(), state: "withdrawn", why: reason })
  d.approvals = d.approvals.filter((x) => !rows.includes(x))
  withdrawn.set(d, [gone, ...(withdrawn.get(d) ?? [])])
  return gone
}
