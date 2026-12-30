import type { components } from "@/api/schema"
import type { WhoAmI } from "@/api/types"
import { list, oneOfRole } from "./investigation"

type Schemas = components["schemas"]
export type Candidate = Schemas["IntakeCandidate"]
/** decision_note, what the decider wrote, joins the schema with the sign-off routes; it shows when the server sends it */
export type Approval = Schemas["Approval"]
export type DossierFact = Schemas["DossierFact"]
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
  return ""
}

/** The rejection that sent the dossier back to Selection, while its new round runs */
export function sentBack(c: Candidate) {
  if (c.phase !== "selection" || (c.round ?? 1) < 2) return undefined
  return c.approvals?.find((a) => a.state === "rejected" || a.state === "changes_requested")
}

/** me holds the role that sent the dossier back, so the next move is theirs too */
export function sentItBack(c: Candidate, me: WhoAmI) {
  const back = sentBack(c)
  return !!back && me.kind !== "agent" && (back.resolving_actor === me.id || !!me.groups?.includes(back.required_role ?? ""))
}

export interface Waiting {
  /** One line: what the idea waits for and on whom */
  text: string
  /** The signed-in person can do it now */
  mine: boolean
}

/** What a shared idea waits for, and on whom */
export function waitingFor(c: Candidate, me: WhoAmI, name: Names): Waiting {
  const adopter = adopterOf(c)
  const mine = adopter !== "" && adopter === me.id
  const who = mine ? "You" : name(adopter)
  const act = (you: string, they: string) => ({ text: `${who} ${mine ? you : they}`, mine })
  switch (c.step) {
    case "adopt":
      return { text: "Someone has to adopt it", mine: false }
    case "start_selection":
      return act("start Selection next", "starts Selection next")
    case "litmus":
      return sentBack(c) ? act("start a new round with a litmus test", "starts a new round with a litmus test") : act("add the litmus test result", "adds the litmus test result")
    case "gate1":
      return act("answer Gate 1: is it worth pre-research?", "answers Gate 1: is it worth pre-research?")
    case "pre_research":
      return act("add what pre-research found", "adds what pre-research found")
    case "gate2":
      return act("answer Gate 2: is it worth a project?", "answers Gate 2: is it worth a project?")
    case "sign_off": {
      const open = EDITORIAL_LANES.map((l) => openSignOff(c, l.lane)).filter((a) => a !== undefined)
      const waiting = list(open.map((a) => oneOfRole(a.required_role ?? "")))
      return {
        text: open.length ? `Waiting for ${waiting} to approve it` : "Waiting for sign-off",
        mine: open.some((a) => signOffBlock(c, a, me) === ""),
      }
    }
    default:
      return { text: c.phase === "promoted" ? "It became a project" : c.ended?.reason ? `It was stopped: ${c.ended.reason}` : "It was stopped", mine: false }
  }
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
