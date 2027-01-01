import type { components } from "@/api/schema"
import type { WhoAmI } from "@/api/types"
import { list, oneOfRole, roleLabel } from "./investigation"
import { asSentence } from "./sentence"

type Schemas = components["schemas"]
export type Candidate = Schemas["IntakeCandidate"]
/** One shared idea on the intake list */
export type IntakeRow = Schemas["IntakeRow"]
/** decision_note, what the decider wrote, joins the schema with the sign-off routes; it shows when the server sends it */
export type Approval = Schemas["Approval"]
export type DossierFact = Schemas["DossierFact"]
/** Who sent an idea back, and why, while their role has yet to say what happens next */
export type IntakeRefusal = Schemas["IntakeRefusal"]
type Names = (actor: string) => string

/** The two sign-offs of Editorial Evaluation (WL-REQ-1609), in the order they show */
export const EDITORIAL_LANES = [
  { lane: "editorial/editor", role: "editors" },
  { lane: "editorial/science-lead", role: "science-leads" },
]

export function adopterOf(c: Candidate) {
  return c.task?.assignee ?? ""
}

/** What the person who decided wrote */
export function decisionNote(a: Approval) {
  return a.decision_note ?? (a.review_kind === "impact" ? "" : a.note) ?? ""
}

/** The open sign-off of one lane on the dossier as it stands */
export function openSignOff(c: Candidate, lane: string) {
  return c.approvals?.find((a) => a.lane === lane && a.state === "awaiting" && a.subject_revision === c.revision)
}

/** The approval of one lane that covers the dossier as it stands */
export function currentApproval(c: Candidate, lane: string) {
  return c.approvals?.find((a) => a.lane === lane && a.state === "approved" && a.subject_revision === c.revision)
}

/** The newest approval of one lane on an earlier version: history, not a sign-off */
export function outdatedApproval(c: Candidate, lane: string) {
  return c.approvals?.find((a) => a.lane === lane && a.state === "approved" && a.subject_revision !== c.revision)
}

/** The names of the people who can still give one editorial sign-off */
export function signersOf(c: Candidate, lane: string) {
  return (c.signers?.find((s) => s.lane === lane)?.people ?? []).map((p) => p.display_name || (p.actor ?? ""))
}

/** Found before Editorial Evaluation sent the idea back: the round that runs now needs its own */
export function isEarlierRound(round: number | undefined, c: Candidate | undefined) {
  return !!round && round < (c?.round ?? 1)
}

/** Why the viewer cannot decide this sign-off, or "" when they can. The server has the last word. */
export function signOffBlock(c: Candidate, approval: Approval, me: WhoAmI): string {
  if (me.kind === "agent") return "Only a person can decide this."
  if (c.idea?.author === me.id) return "You wrote this idea, so someone else has to decide it."
  if (adopterOf(c) === me.id) return "You adopted this idea, so someone else has to decide it."
  if (c.gates?.some((g) => g.decided_by === me.id)) return "You answered a gate on this idea, so someone else has to decide it."
  const other = c.approvals?.find((a) => a.lane !== approval.lane && a.state === "approved" && a.subject_revision === c.revision)
  if (other?.resolving_actor === me.id) return "You gave the other approval. Two different people have to decide."
  if (approval.required_actor && approval.required_actor !== me.id) return "This sign-off was asked of someone else."
  // An older server does not send groups; then the act is offered and the server answers
  if (me.groups && approval.required_role && !me.groups.includes(approval.required_role)) {
    return `Only ${oneOfRole(approval.required_role)} can decide this.`
  }
  // The server names who can still give it. Whoever holds the role and is not among them adopted the idea once.
  const signers = c.signers?.find((s) => s.lane === approval.lane)?.people
  if (me.groups && signers && !signers.some((p) => p.actor === me.id)) return "You adopted this idea before, so someone else has to decide it."
  return ""
}

/** The rejection that sent the dossier back to Selection, while its new round runs */
export function sentBack(c: Candidate) {
  if (c.phase !== "selection" || (c.round ?? 1) < 2) return undefined
  return c.approvals?.find((a) => a.state === "rejected" || a.state === "changes_requested")
}

/** An idea that was sent back waits for whoever holds the role that did so. An older server does not send groups; then the act is offered and the server answers. */
export function holdsRole(me: WhoAmI, role: string) {
  return me.kind !== "agent" && (!me.groups || me.groups.includes(role))
}

/** Who sent the idea back or parked it, and whose turn it is */
export function sentBackTitle({ role = "", parked }: IntakeRefusal) {
  return `The ${roleLabel(role)} ${parked ? "parked this idea" : "sent this back"}. ${asSentence(oneOfRole(role), "")} says what happens next.`
}

/** One line: what a shared idea waits for, and on whom */
export function waitingFor(c: IntakeRow, name: Names): string {
  const act = (you: string, they: string) => (c.your_turn ? `You ${you}` : `${name(c.task?.assignee ?? "")} ${they}`)
  switch (c.step) {
    case "adopt":
      return "Someone has to adopt it"
    case "start_selection":
      return act("start Selection next", "starts Selection next")
    case "litmus":
      return (c.round ?? 1) > 1 ? act("start a new round with a litmus test", "starts a new round with a litmus test") : act("add the litmus test result", "adds the litmus test result")
    case "gate1":
      return act("answer Gate 1: is it worth pre-research?", "answers Gate 1: is it worth pre-research?")
    case "pre_research":
      return act("add what pre-research found", "adds what pre-research found")
    case "gate2":
      return act("answer Gate 2: is it worth a project?", "answers Gate 2: is it worth a project?")
    case "sign_off":
      return c.waits_for?.length ? `Waiting for ${list(c.waits_for.map(oneOfRole))} to approve it` : "Waiting for sign-off"
    case "refused":
      return c.refusal?.parked ? `Parked: ${c.refusal.parked.reason}` : `The ${roleLabel(c.refusal?.role ?? "")} sent it back: ${c.refusal?.reason}`
    default:
      return c.phase === "promoted" ? "It became a project" : c.ended?.reason ? `It was stopped: ${c.ended.reason}` : "It was stopped"
  }
}

/** The signed-in person can give one of the open sign-offs */
export function canSignOff(c: Candidate, me: WhoAmI) {
  return EDITORIAL_LANES.some(({ lane }) => {
    const open = openSignOff(c, lane)
    return !!open && signOffBlock(c, open, me) === ""
  })
}

/** The recorded facts that came after the version `revision` */
export function factsSince(c: Candidate, revision: string): DossierFact[] {
  const facts = c.facts ?? []
  const at = facts.findIndex((f) => f.revision === revision)
  return at < 0 ? [] : facts.slice(at + 1)
}

/** When the version `revision` came to be */
export function revisionAt(c: Candidate, revision: string | undefined) {
  return c.facts?.find((f) => f.revision === revision)?.at ?? ""
}
