import type { components } from "@/api/schema"
import { laneName } from "@/lib/signoffs"
import { decidedSince, isOpen, isRepeated, reopen, shaOf, takeAway, withDecision } from "./as-read"
import { db } from "./db"
import { holds, me, nameOf } from "./people"
import { byHandFacts, stillAsked } from "./signoffsbyhand"

// The example investigations: what a promoted idea becomes, and the rules its
// stages, versions and sign-offs follow. Simplified from the server's: the
// refusals are the same, the storage is not.

type Schemas = components["schemas"]
// decision_note is what the decider wrote; the schema gets it with the sign-off routes
export type Approval = Schemas["Approval"]
type Version = Schemas["DeliverableVersion"]
type Gate = Schemas["PublishGate"]

interface Lane {
  lane: string
  role: string
  commit?: boolean
}

// internal/api/approvalflows/story.json, revision 2
const FLOW: { name: string; stage: string; builtOn: string[]; lanes: Lane[] }[] = [
  { name: "Dataset / data product", stage: "research", builtOn: [], lanes: [] },
  {
    name: "Reproducible analysis",
    stage: "research",
    builtOn: ["Dataset / data product"],
    lanes: [{ lane: "analysis/peer", role: "analysis-reviewers", commit: true }],
  },
  {
    name: "Methodology",
    stage: "research",
    builtOn: ["Reproducible analysis"],
    lanes: [
      { lane: "methodology/science-lead", role: "science-leads" },
      { lane: "methodology/domain-expert", role: "domain-experts" },
    ],
  },
  {
    name: "Scientific report",
    stage: "report",
    builtOn: ["Reproducible analysis", "Methodology"],
    lanes: [
      { lane: "report/buddy", role: "report-buddies" },
      { lane: "report/expert", role: "domain-experts" },
      { lane: "report/journalist", role: "journalists" },
    ],
  },
  {
    name: "Story + social",
    stage: "story",
    builtOn: ["Scientific report"],
    lanes: [
      { lane: "story/editor", role: "editors" },
      { lane: "story/expert", role: "domain-experts" },
      { lane: "story/data-scientist", role: "data-scientists" },
      { lane: "story/publisher", role: "publishers" },
    ],
  },
]

export const STAGES = ["research", "report", "story", "distribution"]

export interface MockDeliverable {
  id: string
  name: string
  stage: string
  builtOn: string[]
  lanes: Lane[]
  /** Oldest first */
  versions: Version[]
  approvals: Approval[]
  /** The sign-offs each answered question opened again */
  reopened: Map<Approval, Schemas["ReopenedSignOff"][]>
  live?: { version: string; at: string }
}

export interface Investigation {
  project: string
  seededBy: string
  history: Schemas["StageDecision"][]
  closed?: { at: string; by: string }
  deliverables: MockDeliverable[]
}

export const investigations = new Map<string, Investigation>()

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

const NOTE_OUTDATED = "nothing was recorded, because there was another change after you read about this one"
const NOTE_OVERTAKEN = "nothing was recorded, because somebody wrote or changed this note after you read it"
export const NOTE_CHANGED = "somebody wrote or changed the note on what this change means after you read it"

/** The hash of an impact review's note, of the empty text while there is none */
export const noteSha = (a: Pick<Approval, "note">) => shaOf(a.note ?? "")

/** Why a note is not recorded: its writer has not read the newest change, or somebody else's note. A note has to say what it is about. */
export function noteUnseen(a: Pick<Approval, "note" | "subject_revision">, input: Schemas["ApprovalNoteInput"]) {
  if (input.revision !== a.subject_revision) return NOTE_OUTDATED
  return input.note === a.note || input.note_sha256 === noteSha(a) ? "" : NOTE_OVERTAKEN
}

let lastId = 1000
export function nextId() {
  return ++lastId
}

export function newApproval(fields: Partial<Approval>): Approval {
  return { id: nextId(), state: "awaiting", review_kind: "review", created_at: new Date().toISOString(), ...fields }
}

export function createInvestigation(project: string, key: string, seededBy: string): Investigation {
  const investigation: Investigation = {
    project,
    seededBy,
    history: [],
    deliverables: FLOW.map((d, i) => {
      const id = `${key}-DEL-${i + 1}`
      return {
        ...d,
        id,
        versions: [],
        approvals: d.lanes.map((l) => laneRow(id, l, "")),
        reopened: new Map(),
      }
    }),
  }
  investigations.set(project, investigation)
  return investigation
}

function laneRow(deliverable: string, l: Lane, revision: string): Approval {
  return newApproval({ entity_kind: "deliverable", entity_id: deliverable, lane: l.lane, required_role: l.role, subject_revision: revision })
}

export function leadOf(project: string) {
  return db.participants[project]?.find((m) => m.lead)?.actor ?? ""
}

export function stageOf(inv: Investigation) {
  return inv.history.at(-1)?.stage ?? ""
}

export function findDeliverable(id: string) {
  for (const inv of investigations.values()) {
    const deliverable = inv.deliverables.find((d) => d.id === id)
    if (deliverable) return { inv, deliverable }
  }
  return undefined
}

/** A sign-off or impact question of any example investigation */
export function investigationApproval(id: string) {
  for (const inv of investigations.values()) {
    for (const deliverable of inv.deliverables) {
      const approval = deliverable.approvals.find((a) => String(a.id) === id)
      if (approval) return { inv, deliverable, approval }
    }
  }
  return undefined
}

function byName(inv: Investigation, name: string) {
  return inv.deliverables.find((d) => d.name === name)!
}

export function current(d: MockDeliverable) {
  return d.versions.at(-1)
}

/** Whether a version of a deliverable, any of them, has every sign-off it needs. One added by hand that nobody gave goes along to the next version, so the earlier one still lacks it. */
function onceSignedOff(d: MockDeliverable) {
  const signOffs = d.approvals.filter((a) => !isImpact(a))
  return d.versions.some(({ revision }, i) => {
    const here = signOffs.filter((a) => a.subject_revision === revision)
    const next = d.versions[i + 1]
    const later = d.versions.slice(i + 1).map((v) => v.revision)
    const wentAlong = signOffs.some((a) => later.includes(a.subject_revision ?? "") && !d.lanes.some((l) => l.lane === a.lane) && a.created_at! < next.created_at!)
    return here.every((a) => a.state === "approved") && d.lanes.every((l) => here.some((a) => a.lane === l.lane)) && !wentAlong
  })
}

/** Why a deliverable cannot take its first version yet, "" when it can: everything it is built on needs a version whose sign-offs are complete (WL-REQ-1994) */
function submitBlocked(inv: Investigation, d: MockDeliverable) {
  if (current(d)) return ""
  const under = d.builtOn.map((name) => byName(inv, name))
  const missing = under.filter((u) => !current(u))
  const unsigned = under.filter((u) => current(u) && !onceSignedOff(u))
  if (!missing.length && !unsigned.length) return ""
  const which = (list: MockDeliverable[], one: string, many: string) => (list.length ? [`${list.map((u) => u.name).join(" and ")}, which ${list.length > 1 ? many : one}`] : [])
  const why = [...which(missing, "has no version yet", "have no version yet"), ...which(unsigned, "is not signed off yet", "are not signed off yet")]
  return `${d.name} is built on ${why.join(", and ")}; ${unsigned.length ? "finish" : "submit"} ${missing.length + unsigned.length > 1 ? "those" : "that"} first`
}

/** The people who say what an upstream change means here: whoever submitted this version, and the lead */
function noteWriters(inv: Investigation, d: MockDeliverable) {
  return [...new Set([current(d)?.created_by ?? "", leadOf(inv.project)])].filter(Boolean)
}

/** Why the viewer may not write the note on an impact question, "" when they may */
function noteRefusal(inv: Investigation, d: MockDeliverable) {
  if (inv.closed) return CLOSED
  const writers = noteWriters(inv, d)
  if (writers.includes(me())) return ""
  return `Only ${writers.map(nameOf).join(" or ")} can write what this change means. That is for whoever submitted the current version, the project's lead and the deputy, while they are on the Crew.`
}

/** Why the viewer may not answer an impact question, "" when they may */
function answerRefusal(inv: Investigation, d: MockDeliverable, a: Approval) {
  if (inv.closed) return CLOSED
  const holds = d.approvals.some((x) => !isImpact(x) && x.state === "approved" && !!x.resolving_actor && (db.me.groups ?? []).includes(x.required_role ?? ""))
  if (!holds) return "only someone who approved this entity can say whether that decision still holds"
  if (!a.note?.trim()) return `Nobody has written yet what this change means. This can be decided once ${noteWriters(inv, d).map(nameOf).join(" or ")} has done that.`
  return ""
}

function act(reason: string): Schemas["ApprovalAct"] {
  return reason ? { allowed: false, reason } : { allowed: true }
}

/** Records what an upstream change means for the deliverable */
export function explainImpact(inv: Investigation, d: MockDeliverable, a: Approval, note: string) {
  mustBeOpen(inv)
  if (!isOpen(a)) throw new Refusal(409, "this approval has already been decided")
  const refused = noteRefusal(inv, d)
  if (refused) throw new Refusal(403, refused)
  if (!note.trim()) throw new Refusal(422, "an impact note needs text")
  a.note = note
}

const isImpact = (a: Approval) => a.review_kind === "impact"

/** What put the approvals of one version in question: open questions, and those that opened its sign-offs again */
function changesUnder(inv: Investigation, d: MockDeliverable, revision: string): Schemas["UpstreamChange"][] {
  return d.approvals
    .filter((a) => isImpact(a) && a.state !== "approved" && a.subject_revision?.startsWith(`${revision}+`))
    .map((a) => {
      const [upstreamId, at] = a.subject_revision!.split("+")[1].split("@")
      const upstream = inv.deliverables.find((x) => x.id === upstreamId)!
      const version = upstream.versions.find((v) => v.revision === at)
      return {
        approval: a.id,
        deliverable: upstreamId,
        name: upstream.name,
        revision: at,
        note: version?.note ?? "",
        submitted_by: version?.created_by ?? "",
        submitted_at: version?.created_at,
        answered_by: a.resolving_actor ?? "",
        answered_at: a.resolved_at ?? null,
        answer: a.decision_note ?? "",
        reopened: d.reopened.get(a) ?? [],
      }
    })
}

export function gate(inv: Investigation, d: MockDeliverable, asked?: string): Gate {
  const newest = current(d)
  const version = asked ? d.versions.find((v) => v.revision === asked || v.ref === asked) : newest
  if (asked && !version) throw new Refusal(404, "not found")
  const revision = version?.revision ?? ""
  const signOffs = d.approvals.filter((a) => !isImpact(a) && a.subject_revision === revision)
  // The sign-offs somebody added beside the flow's, while they are not given
  const byHand = signOffs.filter((a) => a.state !== "approved" && !d.lanes.some((l) => l.lane === a.lane))
  const impact = d.approvals.filter((a) => isImpact(a) && a.state === "awaiting")
  const reasons: string[] = []
  if (inv.closed) reasons.push("This project is closed.")
  if (!version) reasons.push("No version has been submitted yet. Someone in the Crew submits one first.")
  else {
    if (version !== newest) reasons.push(`${revision} is not the current version. The current one is ${newest!.revision}.`)
    for (const l of d.lanes) {
      const state = signOffs.find((a) => a.lane === l.lane)?.state
      if (state === "changes_requested") reasons.push(`Changes were asked for by the ${l.role.replaceAll("-", " ")} (${l.lane}).`)
      else if (state !== "approved") reasons.push(`Waiting for the ${l.role.replaceAll("-", " ")} to sign off (${l.lane}).`)
    }
    for (const a of byHand) {
      const who = a.required_role ? `the ${a.required_role.replaceAll("-", " ")}` : a.required_actor ? nameOf(a.required_actor) : "somebody"
      const name = `(${laneName(a.lane) || "added by hand"})`
      if (a.state === "changes_requested") reasons.push(`Changes were asked for by ${who} ${name}.`)
      else if (a.state === "rejected") reasons.push(`Turned down by ${who} ${name}. Submit a new version.`)
      else reasons.push(`Waiting for ${who} to sign off ${name}.`)
    }
    for (const a of impact) {
      const upstream = a.subject_revision?.split("+")[1]?.split("@") ?? []
      const change = `It is built on ${inv.deliverables.find((x) => x.id === upstream[0])?.name}, which has a new version (${upstream[1]}).`
      reasons.push(inv.closed ? `${change} Nobody had said whether the sign-offs of ${revision} still hold when the project closed.` : `${change} Someone who signed off ${revision} has to say whether that still holds.`)
    }
  }
  const signedOff = !byHand.length && d.lanes.every((l) => signOffs.find((a) => a.lane === l.lane)?.state === "approved")
  const published = !!version && version === newest && d.live?.version === revision && signedOff
  if (version && version === newest && d.live?.version === revision && !signedOff) reasons.push(`${revision} is already live without every sign-off, so it does not count as published.`)
  const allowed = reasons.length === 0
  return {
    ...byHandFacts(inv, d),
    deliverable: d.id,
    name: d.name,
    version: revision,
    allowed,
    reasons,
    sign_offs: signOffs.map(withDecision),
    impact: impact.map((a) => ({ ...withDecision(a), decide: act(answerRefusal(inv, d, a)), write_note: act(noteRefusal(inv, d)), note_sha256: noteSha(a) })),
    published,
    stage: d.stage,
    needs_commit: d.lanes.some((l) => !!l.commit),
    submit_blocked: submitBlocked(inv, d),
    changes: changesUnder(inv, d, revision),
  }
}

export function openTasks(project: string) {
  return db.tasks.filter((t) => t.project === project && !["merged", "completed", "released", "abandoned"].includes(t.state ?? ""))
}

export function projectStage(inv: Investigation): Schemas["ProjectStage"] {
  const stage = stageOf(inv)
  const deliverables = inv.deliverables.map((d) => gate(inv, d))
  const published = deliverables.every((g) => g.published)
  const next = inv.closed ? "" : (STAGES[STAGES.indexOf(stage) + 1] ?? "")
  const notLive = deliverables.filter((g) => !g.published).map((g) => g.name)
  const unfinished = [
    ...openTasks(inv.project).map((t) => `Task ${t.id} is still open: ${t.title}`),
    ...inv.deliverables.filter((d) => d.stage === stage && !gate(inv, d).allowed).map((d) => `${d.name} is not finished`),
  ]
  const before = inv.deliverables.filter((d) => STAGES.indexOf(d.stage) < STAGES.indexOf(stage) && !gate(inv, d).allowed)
  const questions = deliverables.flatMap((g) =>
    (g.impact ?? []).map((a) => {
      const [id, revision] = a.subject_revision?.split("+")[1]?.split("@") ?? []
      return `${g.name} has an open question: do its sign-offs still hold now that ${inv.deliverables.find((x) => x.id === id)?.name} has a new version (${revision})?`
    }),
  )
  if (next === "distribution" || (stage === "distribution" && !inv.closed)) unfinished.push(...questions)
  const everythingLive = `Everything has to be published first. Still missing: ${notLive.join(", ")}.`
  return {
    project: inv.project,
    seeded_by: inv.seededBy,
    lead: leadOf(inv.project),
    stage,
    history: inv.history,
    carryover: stage === "" || inv.closed ? [] : [...(inv.history.length > 1 ? openTasks(inv.project) : []), ...before].map((x) => x.id ?? ""),
    recommend_closure: stage === "distribution" && published && !inv.closed && !questions.length,
    deliverables,
    published,
    next,
    next_blocked: next === "distribution" && !published ? everythingLive : "",
    needs_reason: stage !== "" && unfinished.length > 0,
    unfinished: stage === "" ? [] : unfinished,
    close_blocked: inv.closed ? "The project is already closed." : stage !== "distribution" ? "A project closes from External Distribution." : !published ? everythingLive : "",
    closed_at: inv.closed?.at ?? null,
    closed_by: inv.closed?.by ?? "",
  }
}

const STAGE_WORDS: Record<string, string> = { research: "Research", report: "Report", story: "Story", distribution: "External Distribution" }

const CLOSED = "this project is closed: only tasks that were still open can be finished or dropped"

function mustBeOpen(inv: Investigation) {
  if (inv.closed) throw new Refusal(409, CLOSED)
}

/** What an investigation delivers is changed by its Crew, or an administrator */
function mustPlan(inv: Investigation) {
  if (db.me.admin || db.participants[inv.project]?.some((m) => m.actor === me())) return
  throw new Refusal(403, "only somebody on this project's Crew can change what it delivers and which sign-offs it needs; ask the project lead to add you")
}

function mustLead(inv: Investigation, act: string) {
  const lead = leadOf(inv.project)
  if (!lead) throw new Refusal(403, "this project has no lead: add one on the Crew page first")
  if (lead !== me()) throw new Refusal(403, `only the project lead, ${nameOf(lead)}, can ${act}`)
}

export function enterStage(inv: Investigation, stage: string, notes: string) {
  mustBeOpen(inv)
  mustLead(inv, "move the project to another stage")
  const from = STAGES.indexOf(stageOf(inv))
  const to = STAGES.indexOf(stage)
  if (to < 0) throw new Refusal(422, `there is no stage called ${stage}`)
  if (to === from) throw new Refusal(409, `the project is already in ${STAGE_WORDS[stage]}`)
  if (to > from + 1) throw new Refusal(409, `stages follow one another: the next stage is ${STAGE_WORDS[STAGES[from + 1]]}`)
  const state = projectStage(inv)
  if (to < from && !notes.trim()) throw new Refusal(422, `say why the project goes back to ${STAGE_WORDS[stage]}`)
  if (to > from && state.next_blocked) throw new Refusal(409, state.next_blocked)
  if (to > from && state.needs_reason && !notes.trim()) throw new Refusal(422, `work is unfinished, so say why the project moves on anyway. ${state.unfinished!.join(". ")}.`)
  inv.history = [...inv.history, { stage, reason: notes.trim(), decided_at: new Date().toISOString() }]
}

export function closeInvestigation(inv: Investigation, notes: string) {
  mustBeOpen(inv)
  mustLead(inv, "close the project")
  const state = projectStage(inv)
  if (state.close_blocked) throw new Refusal(409, state.close_blocked)
  if (state.needs_reason && !notes.trim()) {
    const open = [state.deliverables!.some((g) => g.impact?.length) ? "questions about sign-offs" : "", openTasks(inv.project).length ? "tasks" : ""].filter(Boolean).join(" and ")
    throw new Refusal(422, `${open} are still open, so say what happens to them. ${state.unfinished!.join(". ")}.`)
  }
  inv.closed = { at: new Date().toISOString(), by: me() }
}

export function submitVersion(inv: Investigation, d: MockDeliverable, input: Schemas["SubmitVersionInput"]): Version {
  mustBeOpen(inv)
  if (!db.participants[inv.project]?.some((m) => m.actor === me())) {
    throw new Refusal(403, "only the project's Crew submits versions; ask the lead to add you")
  }
  const ref = input.ref?.trim() ?? ""
  if (!ref) throw new Refusal(422, "say which version this is, by commit hash, version name or fingerprint")
  if (d.lanes.some((l) => l.commit) && !/^[0-9a-f]{40}$/.test(ref)) {
    throw new Refusal(422, "give the full commit hash, 40 characters; branch names and short hashes can change meaning")
  }
  const url = input.url?.trim() ?? ""
  if (!url) throw new Refusal(422, "give the address where people can open this version, starting with https://")
  if (!/^https:\/\/[^/?#]/i.test(url)) throw new Refusal(422, "the address must be a full one that starts with https://")
  if (STAGES.indexOf(stageOf(inv)) < STAGES.indexOf(d.stage)) {
    throw new Refusal(409, `${d.name} takes versions once the project is in the ${STAGE_WORDS[d.stage]} stage; the project lead starts it`)
  }
  const blocked = submitBlocked(inv, d)
  if (blocked) throw new Refusal(409, blocked)
  if (current(d)?.ref === ref) throw new Refusal(409, `${ref} is already the current version of ${d.name} (${current(d)!.revision})`)

  const n = d.versions.length + 1
  const version: Version = {
    deliverable: d.id,
    n,
    revision: `v${n}`,
    ref,
    url,
    note: input.note ?? "",
    created_by: me(),
    created_at: new Date().toISOString(),
    built_on: d.builtOn.map((name) => byName(inv, name)).flatMap((u) => (current(u) ? { deliverable: u.id, name: u.name, revision: current(u)!.revision } : [])),
  }
  d.versions.push(version)
  withoutQuestions(d, { state: "new version" })
  // A sign-off somebody added is asked for again on every version, like the flow's own
  const added = d.approvals.filter((a) => !isImpact(a) && !d.lanes.some((l) => l.lane === a.lane) && stillAsked(d, a))
  const lanes = [...d.lanes.map((l) => laneRow(d.id, l, version.revision!)), ...new Map(added.map((a) => [a.lane, a])).values()]
  for (const { lane, required_role, required_actor, created_by } of lanes) {
    const open = d.approvals.find((a) => !isImpact(a) && a.lane === lane && isOpen(a))
    if (open) Object.assign(open, { subject_revision: version.revision, state: "awaiting", resolving_actor: null, resolved_at: null, decision_note: null })
    else d.approvals.push(newApproval({ entity_kind: "deliverable", entity_id: d.id, lane, required_role, required_actor, created_by, subject_revision: version.revision }))
  }
  // What builds on it keeps its approvals and gets one question per change
  for (const dependent of inv.deliverables.filter((x) => x.builtOn.includes(d.name))) {
    const at = current(dependent)?.revision
    // One upstream never asks twice at once: its open question moves to the new version
    const asked = dependent.approvals.find((a) => isImpact(a) && a.state === "awaiting" && a.subject_revision?.startsWith(`${at}+${d.id}@`))
    if (asked) Object.assign(asked, { subject_revision: `${at}+${d.id}@${version.revision}`, note: null })
    else if (at && dependent.approvals.some((a) => !isImpact(a) && a.subject_revision === at && a.state === "approved")) {
      dependent.approvals.push(
        newApproval({ entity_kind: "deliverable", entity_id: dependent.id, lane: "", review_kind: "impact", subject_revision: `${at}+${d.id}@${version.revision}` }),
      )
    }
  }
  return version
}

/** Nobody has to answer the open questions any more, because of `by` */
function withoutQuestions(d: MockDeliverable, by: Parameters<typeof takeAway>[2]) {
  const open = d.approvals.filter((a) => isImpact(a) && a.state === "awaiting")
  for (const a of open) takeAway(a, d.name, by)
  d.approvals = d.approvals.filter((a) => !open.includes(a))
}

/** Decides a deliverable's sign-off or impact question */
export function decideVersion(inv: Investigation, d: MockDeliverable, a: Approval, input: Schemas["DecideApprovalInput"]) {
  if (isRepeated(a, input)) return
  mustBeOpen(inv)
  const newest = current(d)
  if (!isImpact(a)) {
    if (a.required_actor && a.required_actor !== me()) throw new Refusal(403, "this sign-off waits for the reviewer it names, and that is somebody else")
    if (!holds(a.required_role)) throw new Refusal(403, "deciding this approval needs a role you do not hold")
    if (newest?.created_by === me()) throw new Refusal(403, "you submitted this version, so someone else has to sign it off")
  }
  mustHaveReadDecision(a, input, d.name)
  if (!isOpen(a) || (isImpact(a) && a.state !== "awaiting")) throw new Refusal(409, "this approval has already been decided")
  if (!newest) throw new Refusal(422, "nothing has been designated for review yet")
  if (!input.revision) throw new Refusal(422, "say which version you are deciding on")
  if (input.revision !== a.subject_revision) throw versionMoved(a)
  if (input.verdict !== "approve" && !input.note?.trim()) throw new Refusal(422, "say why")
  if (isImpact(a)) {
    const refused = answerRefusal(inv, d, a)
    if (refused) throw new Refusal(refused.startsWith("only someone") ? 403 : 409, refused)
    if (input.note_sha256 !== noteSha(a)) throw Object.assign(new Refusal(409, `nothing was decided, because ${NOTE_CHANGED}`), { changed: a.entity_id })
  }
  const state = { approve: "approved", request_changes: "changes_requested", reject: "rejected" }[input.verdict ?? ""]
  if (!state) throw new Refusal(422, "verdict must be approve, request_changes or reject")
  Object.assign(a, { state, resolving_actor: me(), resolved_at: new Date().toISOString(), decision_note: input.note || null })
  if (isImpact(a) && state !== "approved") {
    const given = d.approvals.filter((x) => !isImpact(x) && x.subject_revision === newest.revision && x.state === "approved")
    d.reopened.set(a, given.map((x) => ({ approval: x.id, approved_by: x.resolving_actor ?? "" })))
    for (const row of given) reopen(row, a)
    withoutQuestions(d, a)
  }
}

export function reportDeliverable(inv: Investigation, d: MockDeliverable, input: Schemas["ReportDeliverableInput"]) {
  mustBeOpen(inv)
  mustPlan(inv)
  const g = gate(inv, d, input.version)
  if (["published", "updated"].includes(input.state ?? "") && !g.allowed) {
    throw new Refusal(409, `${d.name} cannot be reported as published. ${(g.reasons ?? []).join(" ")}`)
  }
  d.live = input.state === "removed" ? undefined : { version: g.version ?? "", at: new Date().toISOString() }
}

export function listedDeliverable(inv: Investigation, d: MockDeliverable): Schemas["Deliverable"] {
  return {
    id: d.id,
    project: inv.project,
    name: d.name,
    description: "",
    url: current(d)?.url ?? "",
    artifact: "",
    label: "",
    version: current(d)?.revision ?? "",
    reported_state: d.live ? "published" : "",
    reported_at: d.live?.at ?? null,
    reported_provenance: d.live ? "user_reported" : "",
    reported_version: d.live?.version ?? "",
    created_by: "",
  }
}

/** The investigation `pnpm dev` opens with: in Report, with one approval in doubt and nobody's word yet on what the change means */
export function seedInvestigations() {
  investigations.clear()
  const inv = createInvestigation("pfas", "PFAS", "IN-104")
  const [dataset, analysis, methodology, report] = inv.deliverables
  inv.history = [
    { stage: "research", reason: "", decided_at: "2026-10-05T08:00:00Z" },
    { stage: "report", reason: "The dataset still misses three waterworks. They answer in November.", decided_at: "2026-11-02T09:30:00Z" },
  ]
  const put = (d: MockDeliverable, by: string, at: string, ref: string, note: string, url = "") => {
    const n = d.versions.length + 1
    d.versions.push({
      deliverable: d.id, n, revision: `v${n}`, ref, url, note, created_by: by, created_at: at,
      built_on: d.builtOn.map((name) => ({ deliverable: byName(inv, name).id, name, revision: current(byName(inv, name))?.revision ?? "" })),
    })
    for (const row of d.approvals) if (row.state === "awaiting") row.subject_revision = `v${n}`
  }
  const approve = (d: MockDeliverable, lane: string, by: string, at: string) => {
    const row = d.approvals.find((a) => a.lane === lane && a.state === "awaiting")!
    Object.assign(row, { state: "approved", resolving_actor: by, resolved_at: at })
  }
  put(dataset, "ingerid", "2026-10-12T11:05:00Z", "sha256:6b1f9f0e8a53d4c2b7e9a1c0f3d85527c94e6b0d12fa7788e3c5a9b4d6e0f112", "Every waterworks that answered, 2019 to 2025.", "https://data.example.org/pfas-no")
  dataset.live = { version: "v1", at: "2026-10-12T12:00:00Z" }
  put(analysis, "ingerid", "2026-10-20T13:10:00Z", "4b825dc642cb6eb9a060e54bf8d69288fbee4904", "First full run.", "https://github.com/sunstoneinstitute/pfas-no-analysis/commit/4b825dc642cb6eb9a060e54bf8d69288fbee4904")
  approve(analysis, "analysis/peer", "liv", "2026-10-22T10:00:00Z")
  put(methodology, "ingerid", "2026-10-26T14:00:00Z", "Methodology, 26 October", "Sampling, limits of detection and what was left out.", "https://docs.example.org/pfas-methodology")
  approve(methodology, "methodology/science-lead", "anaya", "2026-10-28T09:15:00Z")
  approve(methodology, "methodology/domain-expert", "jonas", "2026-10-29T15:40:00Z")
  analysis.approvals.push(laneRow(analysis.id, analysis.lanes[0], "v2"))
  put(analysis, "ingerid", "2026-11-04T08:20:00Z", "9fceb02d0ae598e95dc970b74767f19372d61af8", "Corrects the unit for two waterworks. The number over the limit goes from 12 to 13.", "https://github.com/sunstoneinstitute/pfas-no-analysis/commit/9fceb02d0ae598e95dc970b74767f19372d61af8")
  methodology.approvals.push(
    newApproval({ entity_kind: "deliverable", entity_id: methodology.id, lane: "", review_kind: "impact", subject_revision: `v1+${analysis.id}@v2`, created_at: "2026-11-04T08:20:00Z" }),
  )
  put(report, "tomas", "2026-11-05T14:10:00Z", "Draft 1", "First complete draft.", "https://docs.example.org/pfas-report")
  approve(report, "report/buddy", "liv", "2026-11-06T09:00:00Z")
  return inv
}
