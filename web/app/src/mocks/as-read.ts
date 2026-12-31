import { HttpResponse } from "msw"
import type { components } from "@/api/schema"
import type { ErrorResponse } from "@/api/types"
import { me, nameOf } from "./people"

type Approval = components["schemas"]["Approval"] & { resolving_actor_name?: string | null }

// How the mocks keep an act on what its page showed (WL-REQ-1925): an act must
// name it, and the answer is a refusal once a test has changed it.

/** Stands for the server's hash of a text: another text has another */
export const shaOf = (text: unknown) => `sha of ${JSON.stringify(text)}`

export function refuseChanged(act: string, changed: string, why = `someone changed ${changed} after you read it`) {
  return HttpResponse.json<ErrorResponse>({ error: `nothing was ${act}, because ${why}`, changed }, { status: 409 })
}

export const isOpen = (a: Approval) => a.state === "awaiting" || a.state === "changes_requested"

/** What somebody did to an approval, or to one beside it */
interface Did {
  by?: string | null
  name?: string | null
  review_kind?: string
  /** What a decision left on it; "withdrawn" and "new version" for the other two acts */
  state?: string
  why?: string | null
}

/** The impact answer that opened a sign-off again. It is part of what stands on it: whoever gave it before has not read why it is asked for once more. */
const reopenings = new WeakMap<Approval, Did & { id?: number }>()

/** An impact answer takes the approval of a sign-off back */
export function reopen(a: Approval, answer: Approval) {
  Object.assign(a, { state: "awaiting", resolving_actor: null, resolved_at: null, decision_note: null })
  reopenings.set(a, { id: answer.id, ...didOn(answer) })
}

const didOn = (a: Approval): Did => ({ by: a.resolving_actor, name: a.resolving_actor_name, review_kind: a.review_kind, state: a.state, why: a.decision_note })

/** The hash of the decision that stands on an approval, "nobody yet" included */
export const decisionSha = (a: Approval) => shaOf([a.state, a.resolving_actor ?? null, a.decision_note ?? null, reopenings.get(a) ?? null])

/** The approval as the server gives it: an open one with the decision that stands on it */
export const withDecision = <A extends Approval>(a: A): A => (isOpen(a) ? { ...a, decision_sha256: decisionSha(a) } : a)

const DID: Record<string, string> = { changes_requested: "asked for changes to", approved: "approved", rejected: "rejected", withdrawn: "withdrew this sign-off of" }
const LEAVES: Record<string, string> = { approve: "approved", request_changes: "changes_requested", reject: "rejected" }
type Input = components["schemas"]["DecideApprovalInput"]

/** Whether the decision is the one its writer has recorded already, sent once more because the answer got lost: then it is done, whatever happened since */
export const isRepeated = (a: Approval, { decision_sha256, verdict = "", note = "" }: Input) =>
  !!decision_sha256 && decision_sha256 !== decisionSha(a) && a.resolving_actor === me() && a.state === LEAVES[verdict] && (a.decision_note ?? "") === note.trim()

/** Somebody's act as a clause for the viewer, whose page is from before it, with what came of it and its reason */
function news({ by, name: called, review_kind, state = "", why }: Did, name: string, outcome = "") {
  if (state === "new version") return `there is a new version of ${name}${outcome}`
  const own = by === me()
  const who = own ? "you already" : called || nameOf(by ?? "") || "somebody"
  const unseen = own ? "" : " after you read it"
  const did =
    review_kind === "impact"
      ? `${who} said${unseen} that the approval of ${name} ${state === "approved" ? "still holds" : "no longer holds"}`
      : `${who} ${DID[state]} ${name}${unseen}`
  return `${did}${outcome}${why ? `: “${why}”` : ""}`
}

/** Why a decision on `name` is refused when its writer has not read the one that stands, in the server's words; "" when they have */
export function decidedSince(a: Approval, { decision_sha256, revision }: Input, name: string) {
  if (decision_sha256 === decisionSha(a)) return ""
  if (a.state !== "awaiting") return news(didOn(a), name)
  if (revision && revision !== a.subject_revision) return "" // a new version, which the refusal names
  if (!decision_sha256) return "it does not say which decision you read"
  const again = reopenings.get(a)
  return again ? news(again, name, ", so it is asked for again") : `the decision on ${name} that you read was taken back`
}

const taken = new Map<string, () => { changed: string; why: string }>()

/** An approval on `name` that nobody is asked for any more, and the act that took it away */
export function takeAway(a: Approval, name: string, by: Approval | Did) {
  const did = "entity_id" in by ? didOn(by) : by
  const outcome = did.state === "withdrawn" ? "" : a.review_kind === "impact" ? ", so nobody has to answer this question any more" : ", so this sign-off is no longer asked for"
  taken.set(String(a.id), () => ({ changed: a.entity_id!, why: news(did, name, outcome) }))
}

/** The answer to a decision on an approval that is not there */
export function refuseTaken(id: string) {
  const away = taken.get(id)?.()
  if (away) return refuseChanged("recorded", away.changed, away.why)
  return HttpResponse.json<ErrorResponse>({ error: "this approval was not found: it may no longer be asked for, so open the page again to see what is" }, { status: 404 })
}
