import type { components } from "@/api/schema"
import { type Idea, db, idea } from "./db"
import { decisionSha, isRepeated, takeAway, withDecision } from "./as-read"
import { type Approval, Refusal, createInvestigation, mustHaveReadDecision, newApproval, nextId, versionMoved } from "./investigation"
import { PEOPLE, me, nameOf } from "./people"

// Shared ideas on their way to a project: the rules of Selection and Editorial
// Evaluation (WL-REQ-1609), simplified from the server's. The refusals are the
// same; the storage is not.

type Schemas = components["schemas"]
type Decision = Schemas["Decision"]
type LaunchProposal = Schemas["LaunchProposal"]

export interface Candidate {
  task: Schemas["Task"]
  idea: string
  stage: "idea" | "selection" | "editorial" | "promoted" | "killed"
  round: number
  /** Which round the newest litmus test and pre-research belong to */
  litmusRound: number
  researchRound: number
  gates: Decision[]
  /** Oldest first; the API answers newest first */
  approvals: Approval[]
  facts: Schemas["DossierFact"][]
  /** Who parked it, when and why, while it waits for the role that sent it back */
  parked?: Schemas["IntakeParked"]
  /** Who ended it, when and why */
  ended?: Schemas["IntakeEnd"]
  promotedTo?: string
  /** Everybody who ever adopted it */
  adopters: string[]
}

export const candidates = new Map<string, Candidate>()

const LANES = [
  { lane: "editorial/editor", role: "editors" },
  { lane: "editorial/science-lead", role: "science-leads" },
]

const GATE1_QUESTION = "Is this idea relevant to Sunstone, and is it worth a few days of pre-research?"
const GATE2_QUESTION = "Did pre-research find a signal that justifies a full project?"

let lastTask = 98
let lastEvent = 400

const isOpen = (a: Approval) => a.state === "awaiting"

export function revisionOf(c: Candidate) {
  return c.facts.at(-1)?.revision ?? ""
}

function openGate(c: Candidate, group: string) {
  return c.gates.find((g) => g.group === group && !g.decided_at)
}

export function stepOf(c: Candidate) {
  if (c.stage === "promoted" || c.stage === "killed") return "done"
  if (c.stage === "editorial") return refusedBy(c) ? "refused" : "sign_off"
  if (c.stage === "idea") return c.task.assignee ? "start_selection" : "adopt"
  if (openGate(c, "gate2")) return c.researchRound === c.round ? "gate2" : "pre_research"
  return c.litmusRound === c.round ? "gate1" : "litmus"
}

/** The sign-off that sent the idea back, while its role has yet to say what happens next */
function refusedBy(c: Candidate): Approval | undefined {
  if (c.stage !== "editorial" || c.approvals.some(isOpen)) return undefined
  return c.approvals.findLast((a) => a.state === "rejected" || a.state === "changes_requested")
}

function refusal(c: Candidate): Schemas["IntakeRefusal"] | undefined {
  const a = refusedBy(c)
  return a && { lane: a.lane, role: a.required_role ?? "", by: a.resolving_actor ?? "", at: a.resolved_at ?? "", reason: a.decision_note ?? "", parked: c.parked }
}

export function toCandidate(c: Candidate): Schemas["IntakeCandidate"] {
  const last = (group: string) => c.gates.filter((g) => g.group === group).at(-1)
  return {
    task: c.task,
    idea: db.ideas.find((i) => i.id === c.idea),
    // Adopting an idea takes it into Selection; Gate 1 opens when somebody starts it
    phase: c.stage === "idea" && c.task.assignee ? "selection" : c.stage,
    step: stepOf(c),
    round: c.round,
    gate1: last("gate1"),
    gate2: last("gate2"),
    gates: c.gates,
    approvals: c.approvals.map(withDecision).reverse(),
    revision: revisionOf(c),
    facts: c.facts,
    promoted_to: c.promotedTo,
    signers: signers(c),
    refusal: refusal(c),
    ended: c.ended,
  }
}

/** What the intake list says about it to the signed-in person */
export function toRow(c: Candidate): Schemas["IntakeRow"] {
  const { task, idea: i, phase, step, round, facts, promoted_to, refusal, ended } = toCandidate(c)
  const waitsFor = refusal ? [refusal.role ?? ""] : step === "sign_off" ? c.approvals.filter(isOpen).map((a) => a.required_role ?? "") : []
  const mine = waitsFor.length ? waitsFor.some(iHold) && (!!refusal || !involved(c).has(me())) : step !== "adopt" && step !== "done" && task?.assignee === me()
  return {
    task: { id: task?.id, assignee: task?.assignee },
    idea: { id: i?.id, title: i?.title, author: i?.author, shared: i?.shared },
    phase,
    step,
    round,
    waits_for: waitsFor,
    your_turn: mine,
    changed_at: facts?.at(-1)?.at,
    promoted_to,
    refusal,
    ended,
  }
}

function iHold(role: string) {
  return !!db.me.groups?.includes(role)
}

/** The approvals already given on the dossier as it stands */
function given(c: Candidate) {
  return stepOf(c) === "sign_off" ? c.approvals.filter((a) => a.state === "approved" && a.subject_revision === revisionOf(c)) : []
}

/** Everybody who takes part in the idea and so cannot give a sign-off */
function involved(c: Candidate) {
  const author = db.ideas.find((i) => i.id === c.idea)?.author
  return new Set([author, c.task.assignee, ...c.adopters, ...c.gates.map((g) => g.decided_by), ...given(c).map((a) => a.resolving_actor)])
}

/** Who can still give each sign-off that is not given yet */
function signers(c: Candidate): Schemas["EditorialSigners"][] {
  if (c.stage === "promoted" || c.stage === "killed") return []
  const out = involved(c)
  return LANES.filter((l) => !given(c).some((a) => a.lane === l.lane)).map((l) => ({
    ...l,
    people: PEOPLE.filter((p) => (p.actor === me() ? iHold(l.role) : p.groups.includes(l.role)) && !out.has(p.actor)).map(({ actor, display_name }) => ({ actor, display_name })),
  }))
}

function pose(c: Candidate, group: "gate1" | "gate2") {
  const n = c.gates.filter((g) => g.group === group).length + 1
  c.gates.push({
    id: nextId(),
    task: c.task.id,
    group,
    key: n === 1 ? group : `${group}-${n}`,
    question: group === "gate1" ? GATE1_QUESTION : GATE2_QUESTION,
    decided_at: null,
  })
}

/** Records a fact; while Editorial Evaluation looks at the dossier, that moves its version */
export function recordFact(c: Candidate, type: string, actor = me(), at = new Date().toISOString()) {
  c.facts.push({ revision: `ev${(lastEvent += 3)}`, type, actor, at })
  if (stepOf(c) !== "sign_off") return
  const revision = revisionOf(c)
  for (const l of LANES) {
    const rows = c.approvals.filter((a) => a.lane === l.lane)
    const open = rows.find(isOpen)
    if (open) open.subject_revision = revision
    else c.approvals.push(laneRow(c, l))
  }
}

function laneRow(c: Candidate, l: (typeof LANES)[number]) {
  return newApproval({ entity_kind: "task", entity_id: c.task.id, lane: l.lane, required_role: l.role, subject_revision: revisionOf(c) })
}

/** The candidate of a shared idea; `share` and the seeds make them, a test's own idea gets one on first use */
export function candidateOfIdea(id: string): Candidate | undefined {
  const known = [...candidates.values()].find((c) => c.idea === id)
  if (known) return known
  const shared = db.ideas.find((i) => i.id === id && i.shared)
  return shared && share(shared)
}

export function share(i: Idea): Candidate {
  Object.assign(i, { shared: i.shared || "2026-10-18", status: "intake", task: i.task || `WL-${++lastTask}` })
  const c: Candidate = {
    task: { id: i.task, project: "p1", title: i.title, state: "ready", assignee: "", kind: "task", priority: "medium" },
    idea: i.id ?? "",
    stage: "idea",
    round: 1,
    litmusRound: 0,
    researchRound: 0,
    gates: [],
    approvals: [],
    facts: [],
    adopters: [],
  }
  recordFact(c, "idea.shared", i.author)
  candidates.set(c.task.id ?? "", c)
  return c
}

export function mustBeWritable(c: Candidate) {
  if (c.stage === "promoted") throw new Refusal(409, "this idea has become a project: its dossier can no longer change")
  if (c.stage === "killed") throw new Refusal(409, "this idea was stopped: its dossier can no longer change")
}

function mustAdopt(c: Candidate) {
  mustBeWritable(c)
  if (!c.task.assignee) throw new Refusal(409, "nobody has adopted this idea yet: adopt it first")
  if (c.task.assignee !== me()) throw new Refusal(403, `only ${nameOf(c.task.assignee)}, who adopted this idea, can do this`)
}

function adopt(c: Candidate, assignee: string) {
  c.task.assignee = assignee
  if (assignee) c.adopters.push(assignee)
}

export function assign(c: Candidate, assignee: string) {
  mustBeWritable(c)
  if (c.task.assignee === assignee) return
  if (c.task.assignee && c.task.assignee !== me() && !db.me.admin) {
    throw new Refusal(403, `${nameOf(c.task.assignee)} adopted this idea. Only ${nameOf(c.task.assignee)} or an administrator can hand it to somebody else.`)
  }
  adopt(c, assignee)
  recordFact(c, "task.assigned")
}

/** Whose move it is on an idea that was sent back, as the server says it */
function notYourMove(back: Approval) {
  const [the, one] = back.required_role === "editors" ? ["The Editor", "An Editor"] : ["The Science Lead", "The Science Lead"]
  return new Refusal(403, `${the} sent this back. ${one} says what happens next: revise, park or close.`)
}

/** Only the role that sent the idea back moves it, whoever holds it now */
function mustMove(back: Approval) {
  if (!iHold(back.required_role ?? "")) throw notYourMove(back)
}

/**
 * Whoever starts Selection on a person's pitch takes it on; an agent's pitch has to be adopted first.
 * On an idea that was sent back it starts the next round.
 */
export function startSelection(c: Candidate) {
  const back = refusedBy(c)
  if (back) {
    mustMove(back)
    c.stage = "selection"
    c.round += 1
    c.parked = undefined
    recordFact(c, "intake.selection_started")
    pose(c, "gate1")
    return
  }
  mustBeWritable(c)
  if (c.round > 1) throw new Refusal(409, "Selection has already started on this idea.")
  const author = db.ideas.find((i) => i.id === c.idea)?.author
  if (!c.task.assignee && db.crew.some((p) => p.actor === author)) assign(c, me())
  mustAdopt(c)
  if (c.stage !== "idea") throw new Refusal(409, "Selection has already started")
  c.stage = "selection"
  c.task.state = "in_progress"
  pose(c, "gate1")
}

export function recordLitmus(c: Candidate, input: Schemas["CreateLitmusTestInput"]) {
  mustBeWritable(c)
  if (c.stage === "idea") throw new Refusal(409, "Selection has not started yet: the person who adopts the idea starts it")
  if (!input.summary?.trim()) throw new Refusal(422, "say what the litmus test found")
  const tests = (db.litmusTests[c.idea] ??= [])
  const test = { recommendations: [], ...input, summary: input.summary, id: String(tests.length + 1), round: c.round }
  tests.unshift(test)
  c.litmusRound = c.round
  recordFact(c, "idea.finding_recorded")
  return test
}

/** Nobody answers a gate while the idea waits for the role that sent it back */
function mustNotBeRefused(c: Candidate) {
  const back = refusedBy(c)
  if (back) throw notYourMove(back)
}

/** The open question of the gate asked for; otherwise what comes first */
function mustBeOpen(c: Candidate, group: "gate1" | "gate2") {
  const open = c.gates.find((g) => !g.decided_at)
  if (!c.gates.length) throw new Refusal(409, "Selection has not started yet. Start it before you record a gate.")
  if (!open) throw new Refusal(409, "Both gates are recorded. The idea now waits for the Editor and the Science Lead.")
  if (open.group === group) return open
  throw new Refusal(409, group === "gate1" ? "Gate 1 is already recorded for this round. Gate 2 comes next." : "Gate 1 comes first. Record a yes there before Gate 2.")
}

export function answerGate1(c: Candidate, input: Schemas["Gate1Input"]) {
  if (!["yes", "no", "unsure"].includes(input.value ?? "")) throw new Refusal(422, "Answer Gate 1 with yes, no or unsure.", "value")
  mustNotBeRefused(c)
  mustAdopt(c)
  const row = mustBeOpen(c, "gate1")
  if (input.value === "yes" && c.litmusRound !== c.round) throw new Refusal(409, "Record a litmus test for this round before you answer yes at Gate 1.")
  Object.assign(row, { answer: { value: input.value, notes: input.notes ?? "" }, decided_by: me(), decided_at: new Date().toISOString() })
  pose(c, input.value === "yes" ? "gate2" : "gate1")
}

export function recordResearch(c: Candidate, findings: string[]) {
  mustBeWritable(c)
  if (c.stage !== "editorial" && !openGate(c, "gate2")) {
    throw new Refusal(409, "pre-research opens when Gate 1 is answered yes")
  }
  if (!findings.some((f) => f.trim())) throw new Refusal(422, "write down at least one finding")
  db.preResearch[c.idea] = { date: new Date().toISOString().slice(0, 10), round: c.round, findings }
  c.researchRound = c.round
  recordFact(c, "idea.finding_recorded")
}

/** The words that stand for something else in an id: WL-REQ-5 */
const RESERVED_KEYS = ["SPEC", "ADR", "PLAN", "REQ", "RULE", "MILE", "DEL", "US"]
const CREW_ROLES = ["member", "data-scientist", "domain-expert", "editor", "engineer", "reporter", "science-lead"]

/** Refuses a project that could not be created today, as the server words it, and names the field */
function checkProposal(p: LaunchProposal) {
  const refuse = (field: string, message: string) => {
    throw new Refusal(422, message, field)
  }
  const person = (field: string, actor = "") => {
    if (!db.crew.some((c) => c.actor === actor)) refuse(field, `"${nameOf(actor)}" is not a person in Worklode. Name somebody who has logged in.`)
  }
  const key = p.key?.trim().toUpperCase() ?? ""
  if (!/^[A-Z][A-Z0-9]{1,9}$/.test(key)) refuse("key", "Give the project a key of 2 to 10 capital letters and digits that starts with a letter, for example RIVERS.")
  if (RESERVED_KEYS.includes(key)) refuse("key", `${key} is reserved. Choose another key.`)
  if (!p.name?.trim()) refuse("name", "Give the project a name.")
  if (!p.lead) refuse("lead", "Name the person who leads the project.")
  if (!p.review_due) refuse("review_due", "Give the date of the internal review as YYYY-MM-DD.")
  if (!p.publication_due) refuse("publication_due", "Give the date of the publication as YYYY-MM-DD.")
  if (p.publication_due! < p.review_due!) refuse("publication_due", "Publication cannot come before the internal review.")
  person("lead", p.lead)
  const named = new Set<string>()
  for (const { actor = "", role } of p.crew ?? []) {
    const as = role || CREW_ROLES[0]
    if (!CREW_ROLES.includes(as)) refuse("crew", `"${as}" is not a Crew role. Choose one of ${CREW_ROLES.join(", ")}.`)
    person("crew", actor)
    if (named.has(`${actor} ${as}`)) refuse("crew", `${nameOf(actor)} is named twice as ${as}.`)
    named.add(`${actor} ${as}`)
  }
  if (db.projects.some((x) => x.key === key)) throw new Refusal(409, `Another project already uses the key ${key}. The adopter has to choose another key in the proposal.`)
}

export function answerGate2(c: Candidate, input: Schemas["Gate2Input"]) {
  const picked = input.picked ?? ""
  if (!["accept", "narrow", "park", "stop"].includes(picked)) throw new Refusal(422, "Answer Gate 2 with accept, narrow, park or stop.", "picked")
  if (picked === "narrow" && !input.notes?.trim()) throw new Refusal(422, "Write down the narrowed question.", "notes")
  const passes = picked === "accept" || picked === "narrow"
  if (passes && !input.proposal) throw new Refusal(422, "Describe the project this idea would become: its key, name, lead and dates.", "proposal")
  mustNotBeRefused(c)
  mustAdopt(c)
  const row = mustBeOpen(c, "gate2")
  if (c.researchRound !== c.round) throw new Refusal(409, "Record the pre-research findings of this round before Gate 2.")
  if (passes) checkProposal(input.proposal!)
  Object.assign(row, { answer: { picked: [picked], notes: input.notes ?? "" }, decided_by: me(), decided_at: new Date().toISOString() })
  const found = db.ideas.find((i) => i.id === c.idea)!
  if (picked === "park") pose(c, "gate2")
  else if (picked === "stop") kill(c, input.notes ?? "")
  else {
    found.proposal = input.proposal
    recordFact(c, "intake.gate_answered")
    c.stage = "editorial"
    for (const l of LANES) c.approvals.push(laneRow(c, l))
  }
}

export function changeProposal(c: Candidate, proposal: LaunchProposal) {
  mustAdopt(c)
  if (c.stage !== "editorial") throw new Refusal(409, "The proposed project is part of Gate 2. Record Gate 2 with it.")
  checkProposal(proposal)
  db.ideas.find((i) => i.id === c.idea)!.proposal = proposal
  recordFact(c, "intake.proposal_changed")
}

function kill(c: Candidate, reason: string) {
  c.ended = { by: me(), at: new Date().toISOString(), reason: reason.trim() }
  c.stage = "killed"
  c.task.state = "abandoned"
}

/** Refuses parking or closing by anybody but the role that sent the idea back, and on any other idea */
function mustBeSentBack(c: Candidate, done: string, atGate2: string) {
  mustBeWritable(c)
  const back = refusedBy(c)
  if (back) return mustMove(back)
  if (c.stage === "editorial") throw new Refusal(409, `The Editor and the Science Lead are deciding on this idea. It can be ${done} if one of them sends it back.`)
  throw new Refusal(409, `Only an idea that the Editor or the Science Lead sent back can be ${done} here. Any other is ${done} at Gate 2, where the person who adopted it answers ${atGate2}.`)
}

/** The role that sent the idea back leaves it where it is, for now */
export function parkCandidate(c: Candidate, reason: string) {
  if (!reason.trim()) throw new Refusal(422, "Say why you are parking this idea.", "reason")
  mustBeSentBack(c, "parked", "park")
  if (c.parked?.reason === reason.trim()) return
  recordFact(c, "intake.parked")
  c.parked = { by: me(), at: new Date().toISOString(), reason: reason.trim() }
  c.facts.at(-1)!.reason = c.parked.reason
}

/** The role that sent the idea back ends it */
export function closeCandidate(c: Candidate, reason: string) {
  if (!reason.trim()) throw new Refusal(422, "Say why you are closing this idea.", "reason")
  mustBeSentBack(c, "closed", "stop")
  recordFact(c, "intake.closed")
  c.facts.at(-1)!.reason = reason.trim()
  kill(c, reason)
}

/** Records one editorial decision; the second approval creates the project and returns its id */
/** The open sign-off of one lane, decided by the viewer as the page shows it */
export function decideAsRead(c: Candidate, lane: string, verdict: "approve" | "request_changes" | "reject", note?: string) {
  const a = c.approvals.find((x) => x.lane === lane && x.state === "awaiting")!
  return decideEditorial(c, a, { verdict, note, revision: revisionOf(c), decision_sha256: decisionSha(a) })
}

export function decideEditorial(c: Candidate, a: Approval, input: Schemas["DecideApprovalInput"]): string | undefined {
  if (isRepeated(a, input)) return c.promotedTo
  const { author, title } = db.ideas.find((i) => i.id === c.idea) ?? {}
  if (me() === author) throw new Refusal(403, "This is your own idea, so somebody else has to sign it off.")
  if (me() === c.task.assignee) throw new Refusal(403, "You took this idea through Selection, so somebody else has to sign it off.")
  if (c.gates.some((g) => g.decided_by === me())) throw new Refusal(403, "You recorded a gate on this idea, so somebody else has to sign it off.")
  if (c.adopters.includes(me())) throw new Refusal(403, "You adopted this idea before, so somebody else has to sign it off.")
  if (!(db.me.groups ?? []).includes(a.required_role ?? "")) throw new Refusal(403, "deciding this approval needs a role you do not hold")
  const current = c.approvals.filter((x) => x.subject_revision === revisionOf(c))
  if (current.some((x) => x.lane !== a.lane && x.resolving_actor === me())) {
    throw new Refusal(403, "You already gave the other sign-off on this idea. The two have to come from two people.")
  }
  mustHaveReadDecision(a, input, `the idea “${title}”`)
  mustBeWritable(c)
  if (!isOpen(a)) throw new Refusal(409, "this approval has already been decided")
  if (!input.revision) throw new Refusal(422, "say which version you are deciding on")
  if (input.revision !== a.subject_revision) throw versionMoved(a)
  if (input.verdict !== "approve" && !input.note?.trim()) throw new Refusal(422, "say why")

  if (input.verdict !== "approve") {
    // The first refusal decides whose move it is: nobody is asked for the other one any more
    resolve(a, input.verdict === "reject" ? "rejected" : "changes_requested", input.note)
    for (const x of c.approvals.filter(isOpen)) takeAway(x, `the idea “${title}”`, a)
    c.approvals = c.approvals.filter((x) => !isOpen(x))
    c.parked = undefined
    return undefined
  }
  const both = current.some((x) => x.lane !== a.lane && x.state === "approved")
  if (both) {
    const proposal = db.ideas.find((i) => i.id === c.idea)?.proposal
    if (db.projects.some((p) => p.key === proposal?.key)) {
      throw new Refusal(409, `the project key ${proposal?.key} is already taken: ${nameOf(c.task.assignee ?? "")} can change it in the project plan`)
    }
  }
  resolve(a, "approved", input.note)
  if (!both) return undefined
  c.promotedTo = promote(c)
  c.stage = "promoted"
  c.task.state = "completed"
  return c.promotedTo
}

function resolve(a: Approval, state: string, note?: string) {
  Object.assign(a, { state, resolving_actor: me(), resolved_at: new Date().toISOString(), decision_note: note || null })
}

function promote(c: Candidate): string {
  const proposal = db.ideas.find((i) => i.id === c.idea)!.proposal!
  const id = proposal.key!.toLowerCase()
  db.projects.push({ id, key: proposal.key, name: proposal.name, horizon: "bounded", repos: [], approval_flow_name: "story", approval_flow_rev: "2" })
  const members = (proposal.crew ?? []).filter((m) => m.actor !== proposal.lead)
  const leadRole = proposal.crew?.find((m) => m.actor === proposal.lead)?.role ?? "member"
  db.participants[id] = [
    { actor: proposal.lead, display_name: nameOf(proposal.lead!), roles: [leadRole], lead: true },
    ...members.map((m) => ({ actor: m.actor, display_name: nameOf(m.actor!), roles: [m.role ?? "member"], lead: false })),
  ]
  db.summaries[id] = { past_due: [], awaiting_review: [], workloads: [] }
  createInvestigation(id, proposal.key!, c.task.id!)
  return id
}

/** Puts one seeded idea in the pipeline */
function seed(fields: Parameters<typeof idea>[0], assignee = "", facts: [type: string, actor: string, at: string][] = []): Candidate {
  let i = db.ideas.find((x) => x.id === fields.id)
  if (!i) db.ideas.push((i = idea(fields)))
  const c = share(i)
  adopt(c, assignee)
  c.facts = []
  for (const [type, actor, at] of [["idea.shared", i.author ?? "", `${i.shared}T08:00:00Z`] as const, ...facts]) recordFact(c, type, actor, at)
  return c
}

const answered = (value: string, by: string, at: string, notes = "") => ({
  answer: value === "yes" ? { value, notes } : { picked: [value], notes },
  decided_by: by,
  decided_at: at,
})

/** Ideas at every step, so `pnpm dev` shows each state without walking to it */
export function seedCandidates() {
  candidates.clear()
  lastTask = 98
  lastEvent = 400
  const story = { type: "story-pitch", story_type: "data-story" }

  // Gate 2 waits for the signed-in person
  const stations = seed({ id: "idea_000000000002", author: "ada" }, "actor-1", [
    ["task.assigned", "actor-1", "2026-10-09T09:20:00Z"],
    ["idea.finding_recorded", "actor-1", "2026-10-09T13:00:00Z"],
    ["idea.finding_recorded", "actor-1", "2026-10-12T10:00:00Z"],
    ["idea.finding_recorded", "actor-1", "2026-10-15T16:30:00Z"],
  ])
  Object.assign(stations, { stage: "selection", litmusRound: 1, researchRound: 1 })
  pose(stations, "gate1")
  Object.assign(stations.gates[0], answered("yes", "actor-1", "2026-10-12T10:30:00Z", "Start with the Alps."))
  pose(stations, "gate2")

  // Nobody has adopted this one
  seed({
    id: "idea_000000000004", author: "tomas", title: "Which school buildings have mould?", ...story, submitted: "2026-10-14", shared: "2026-10-14", task: "WL-5",
    body: "Parents in four towns say the same thing: the classrooms smell of mould and nobody can show them a report.\n\nThe municipalities inspect every school building. If the reports are public, we can show which buildings wait for repairs, and for how long.",
  })

  // Editorial Evaluation, with one approval that a later change left behind
  const rent = seed({
    id: "idea_000000000005", author: "tomas", title: "Who can still afford to rent in Tromsø?", ...story, submitted: "2026-10-01", shared: "2026-10-01", task: "WL-6",
    body: "Rents rose faster in Tromsø than in Oslo. Who moves out, and where do they go?",
    proposal: {
      key: "RENT", name: "Who can still afford to rent in Tromsø?", lead: "ingerid",
      crew: [{ actor: "ingerid", role: "data-scientist" }, { actor: "tomas", role: "reporter" }, { actor: "jonas", role: "domain-expert" }],
      review_due: "2026-12-11", publication_due: "2027-01-22",
    },
  }, "ingerid", [
    ["task.assigned", "ingerid", "2026-10-02T07:30:00Z"],
    ["idea.finding_recorded", "ingerid", "2026-10-05T09:00:00Z"],
    ["idea.finding_recorded", "ingerid", "2026-10-13T14:00:00Z"],
    ["intake.gate_answered", "ingerid", "2026-10-14T08:10:00Z"],
  ])
  db.litmusTests.idea_000000000005 = [{ id: "1", date: "2026-10-05", summary: "Relevant to everyone who rents, and nobody has joined the rent data with the moving data yet.", recommendations: ["Keep it to one city."], round: 1 }]
  db.preResearch.idea_000000000005 = {
    date: "2026-10-13",
    round: 1,
    findings: ["Statistics Norway publishes rents by city and flat size every year.", "The population register has moves between municipalities, by age."],
  }
  Object.assign(rent, { stage: "editorial", litmusRound: 1, researchRound: 1 })
  pose(rent, "gate1")
  Object.assign(rent.gates[0], answered("yes", "ingerid", "2026-10-05T09:30:00Z"))
  pose(rent, "gate2")
  Object.assign(rent.gates[1], answered("accept", "ingerid", "2026-10-14T08:10:00Z"))
  for (const l of LANES) rent.approvals.push(laneRow(rent, l))
  Object.assign(rent.approvals[1], { state: "approved", resolving_actor: "anaya", resolved_at: "2026-10-15T12:05:00Z" })
  recordFact(rent, "idea.updated", "tomas", "2026-10-16T09:45:00Z")

  // The example project's idea, and one that was stopped
  const pfas = seed({ id: "idea_000000000006", author: "tomas", title: "Forever chemicals in Norwegian tap water", ...story, submitted: "2026-09-10", shared: "2026-09-10", task: "IN-104", body: "PFAS turns up in tap water. Which waterworks are over the new limit?" }, "ingerid")
  Object.assign(pfas, { stage: "promoted", promotedTo: "pfas" })
  pfas.task.state = "completed"
  const bikes = seed({ id: "idea_000000000007", author: "liv", title: "Do city bikes replace car trips?", submitted: "2026-09-12", shared: "2026-09-12", task: "WL-7", body: "Three cities publish their trips." }, "liv")
  Object.assign(bikes, {
    stage: "killed",
    litmusRound: 1,
    researchRound: 1,
    ended: { by: "liv", at: "2026-09-22T10:00:00Z", reason: "The trip data has no way to tell which trips replaced a car." },
  })
  bikes.task.state = "abandoned"
  pose(bikes, "gate1")
  Object.assign(bikes.gates[0], answered("yes", "liv", "2026-09-15T10:00:00Z"))
  pose(bikes, "gate2")
  Object.assign(bikes.gates[1], answered("stop", "liv", "2026-09-22T10:00:00Z", "The trip data has no way to tell which trips replaced a car."))
}
