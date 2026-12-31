import type { components } from "@/api/schema"

type Schemas = components["schemas"]
export type Candidate = Schemas["IntakeCandidate"]
/** decision_note, what the decider wrote, joins the schema with the sign-off routes; it shows when the server sends it */
export type Approval = Schemas["Approval"]
export type DossierFact = Schemas["DossierFact"]
export function adopterOf(c: Candidate) {
  return c.task?.assignee ?? ""
}

/** What the person who decided wrote */
export function decisionNote(a: Approval) {
  return a.decision_note ?? (a.review_kind === "impact" ? "" : a.note) ?? ""
}

/** Found before Editorial Evaluation sent the idea back: the round that runs now needs its own */
export function isEarlierRound(round: number | undefined, c: Candidate | undefined) {
  return !!round && round < (c?.round ?? 1)
}
