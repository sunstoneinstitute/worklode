import type { components } from "@/api/schema"
import { decidedSince } from "./as-read"

// What the mocks of an investigation share: its sign-offs, and how an act that
// the process does not allow is refused

type Schemas = components["schemas"]
// decision_note is what the decider wrote; the schema gets it with the sign-off routes
export type Approval = Schemas["Approval"]

/** An act the process does not allow; the handler answers it as the server does */
export class Refusal extends Error {
  status: number
  /** The message by the field it is about, when the server names one */
  fields?: Record<string, string>
  /** What changed after the page showed it, on a refusal to act on the new version */
  changed?: string
  constructor(status: number, message: string, field?: string) {
    super(message)
    this.status = status
    if (field) this.fields = { [field]: message }
  }
}

/** The version a decision names is not the one under review any more */
export function versionMoved(a: Approval) {
  return Object.assign(new Refusal(409, "nothing was decided, because the version under review changed after you read it"), { changed: a.entity_id })
}

/** Refuses a decision on `name` whose writer has not read the one that stands */
export function mustHaveReadDecision(a: Approval, input: Schemas["DecideApprovalInput"], name: string) {
  const why = decidedSince(a, input, name)
  if (why) throw Object.assign(new Refusal(409, `nothing was recorded, because ${why}`), { changed: a.entity_id })
}

let lastId = 1000
export function nextId() {
  return ++lastId
}

export function newApproval(fields: Partial<Approval>): Approval {
  return { id: nextId(), state: "awaiting", review_kind: "review", created_at: new Date().toISOString(), ...fields }
}
