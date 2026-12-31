import type { components } from "@/api/schema"
import type { Project, WhoAmI } from "@/api/types"
import type { Tone } from "@/components/view/chip"
import type { Approval } from "./intake"
import { oneOfRole, stageLabel } from "./investigation"
import { asSentence } from "./sentence"

export type PublishGate = components["schemas"]["PublishGate"]
export type DeliverableVersion = components["schemas"]["DeliverableVersion"]
export type ProjectStage = components["schemas"]["ProjectStage"]
export type UpstreamChange = components["schemas"]["UpstreamChange"]
export type ImpactQuestion = components["schemas"]["ImpactQuestion"]

/** A project's own stages, in order */
export const PROJECT_STAGES = ["research", "report", "story", "distribution"]

/** An engineering project has no stages and no sign-off path; a story does (WL-REQ-1602) */
export function isInvestigation(project: Project | undefined) {
  return project?.labels?.kind === "sunstone-story" || project?.approval_flow_name === "story"
}

/** "v3" as people say it */
export function versionLabel(revision: string | undefined) {
  const n = /^v(\d+)$/.exec(revision ?? "")
  return n ? `version ${n[1]}` : (revision ?? "")
}

/** Still waiting for a final decision */
export function isOpen(a: Approval) {
  return a.state === "awaiting" || a.state === "changes_requested"
}

/** The stage that has to start before a deliverable takes versions; "" when it takes them now */
export function opensIn(gate: PublishGate, stage: ProjectStage) {
  return PROJECT_STAGES.indexOf(gate.stage ?? "") > PROJECT_STAGES.indexOf(stage.stage ?? "") ? (gate.stage ?? "") : ""
}

/** What was reported about a deliverable that is live: which version, since when */
export interface Live {
  version: string
  at: string
}

export function liveOf(d: components["schemas"]["Deliverable"] | undefined): Live | undefined {
  return d && ["published", "updated"].includes(d.reported_state ?? "") ? { version: d.reported_version ?? "", at: d.reported_at ?? "" } : undefined
}

/** How far the current version is, in one word or three */
export function standing(gate: PublishGate, live: Live | undefined, opens: string): { tone: Tone; label: string } {
  if (gate.published) return { tone: "good", label: "Published" }
  if (live && gate.version && live.version === gate.version) return { tone: "bad", label: "Live without its sign-offs" }
  if (!gate.version) return { tone: "neutral", label: opens ? `Opens in ${stageLabel(opens)}` : "No version yet" }
  if (gate.impact?.length) return { tone: "bad", label: "Approval in doubt" }
  if (gate.allowed) return { tone: "info", label: "Ready to publish" }
  if (gate.sign_offs?.some((a) => a.state === "changes_requested" || a.state === "rejected")) return { tone: "bad", label: "Changes asked for" }
  return { tone: "warn", label: "Waiting for sign-off" }
}

/** What opened this sign-off again after it had been given, and who had given it */
export function openedAgain(gate: PublishGate, a: Approval) {
  if (a.state !== "awaiting") return undefined
  const change = gate.changes?.findLast((c) => c.reopened?.some((r) => r.approval === a.id))
  return change && { change, approvedBy: change.reopened?.find((r) => r.approval === a.id)?.approved_by ?? "" }
}

/** An impact question names what it is about: `v1+PFAS-DEL-2@v2` is version 1, built on PFAS-DEL-2, now at version 2 */
export function upstreamOf(a: Approval) {
  const found = /\+(.+)@([^@]+)$/.exec(a.subject_revision ?? "")
  return found ? { deliverable: found[1], revision: found[2] } : undefined
}

/** Why the viewer cannot give this sign-off, or "" when they can. The server has the last word. */
export function versionBlock(a: Approval, submitter: string, me: WhoAmI, name: (actor: string) => string): string {
  if (me.kind === "agent") return "Only a person can sign off a version."
  if (a.required_actor && a.required_actor !== me.id) return `Waiting for ${name(a.required_actor)}.`
  if (me.groups && a.required_role && !me.groups.includes(a.required_role)) return `Waiting for ${oneOfRole(a.required_role)}.`
  if (submitter === me.id) return "You submitted this version, so someone else has to sign it off."
  return ""
}

/** The people whose approval an impact question is about */
export function approversOf(gate: PublishGate) {
  return [...new Set((gate.sign_offs ?? []).filter((a) => a.state === "approved").map((a) => a.resolving_actor ?? ""))].filter(Boolean)
}

/** What the viewer may decide on one deliverable: whether an earlier approval holds, or a sign-off */
export function mayDecide(gate: PublishGate, submitter: string, me: WhoAmI): "question" | "sign-off" | "" {
  if (gate.impact?.some((q) => q.decide?.allowed)) return "question"
  return gate.version && gate.sign_offs?.some((a) => isOpen(a) && versionBlock(a, submitter, me, (x) => x) === "") ? "sign-off" : ""
}

/** What waits for the viewer. Without their groups nobody can be told that a role waits for them. */
export function waitsForMe(gate: PublishGate, submitter: string, me: WhoAmI) {
  // Nobody can answer a question before its note is written
  if (gate.impact?.some((q) => q.write_note?.allowed && !q.note)) return "note"
  const act = mayDecide(gate, submitter, me)
  return act === "sign-off" && !me.groups ? "" : act
}

/** What somebody called a sign-off, "" when nobody did: Worklode then gives it a lane like `by-hand/role:editors` (WL-REQ-1607) */
export function laneName(lane = "") {
  return /^by-hand(\/|$)/.test(lane) ? "" : lane
}

/** The sign-off a reason is about, `analysis/peer`: every such reason closes its first sentence with it */
const LANE = /^((?:Waiting for|Changes were asked for by|Turned down by) .*?) \((.+)\)\.( Submit a new version\.)?$/

/**
 * What else keeps a version from being published. The card says the rest in
 * its own words: each sign-off, each question about an earlier approval, that
 * there is no version yet, and that the project is closed.
 */
export function otherReasons(gate: PublishGate) {
  const lanes = (gate.sign_offs ?? []).map((a) => laneName(a.lane))
  return (gate.reasons ?? [])
    .filter((r) => {
      const lane = LANE.exec(r)?.[2]
      if (lane) return !lanes.includes(lane === "added by hand" ? "" : lane)
      if (gate.impact?.length && r.startsWith("It is built on ")) return false
      return !r.startsWith("No version has been submitted yet.") && r !== "This project is closed."
    })
    .map(plainReason)
}

/** A publish gate's reason without the names only the server uses: "Waiting for the editor to sign off." */
export function plainReason(reason: string) {
  return asSentence(reason.replace(LANE, "$1.$3").replaceAll(/\bv(\d+)\b/g, "version $1"))
}

const FULL_HASH = /(?:^|[^0-9a-f])([0-9a-f]{40})(?:[^0-9a-f]|$)/i
const SHORT_COMMIT_LINK = /github\.com\/[^/]+\/[^/]+\/(?:commit|pull\/\d+\/(?:commits|changes))\/[0-9a-f]{4,39}(?:[/?#]|$)/i

/** The full commit hash in a pasted GitHub link or text; `shortened` when the link has only part of one */
export function commitIn(text: string): { hash: string; shortened: boolean } {
  const hash = FULL_HASH.exec(text)?.[1]?.toLowerCase() ?? ""
  return { hash, shortened: !hash && SHORT_COMMIT_LINK.test(text) }
}

/** The SHA-256 fingerprint of a file, computed in the browser: the file goes nowhere */
export async function fingerprint(file: Blob) {
  const digest = await crypto.subtle.digest("SHA-256", await file.arrayBuffer())
  return `sha256:${Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, "0")).join("")}`
}
