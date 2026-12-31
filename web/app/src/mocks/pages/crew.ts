import { HttpResponse, http } from "msw"
import type { CrewHistoryEntry, CrewInvitation } from "@/api/crew"
import type { components } from "@/api/schema"
import { db } from "../db"
import { Refusal, investigations, nextId } from "../investigation"
import { me, nameOf } from "../people"
import { act } from "./stage"

// A project's Crew (WL-REQ-1605): its roster, invitations, the steps of a
// lead handoff, and its history, with the server's rules and words.

type Schemas = components["schemas"]
type Handoff = Schemas["LeadHandoff"]

const invitations: Record<string, CrewInvitation[]> = {}
const history: Record<string, CrewHistoryEntry[]> = {}

function roster(id: unknown) {
  const members = db.participants[String(id)]
  if (!members) throw new Refusal(404, "not found")
  return members
}

/** The roster of a project that can still change */
function open(id: unknown) {
  if (investigations.get(String(id))?.closed) throw new Refusal(409, "this project is closed: only tasks that were still open can be finished or dropped")
  return roster(id)
}

function record(project: string, text: string) {
  history[project] = [{ event: nextId(), at: new Date().toISOString(), text, by: me() }, ...(history[project] ?? [])]
}

/** An investigation's Crew is changed by the people on it, and its deputy chosen by its lead */
function mustBeInCharge(project: string, deputy = false) {
  const members = open(project)
  if (!investigations.has(project) || db.me.admin) return
  if (!members.some((m) => m.actor === me())) throw new Refusal(403, "only somebody on this project's Crew can change it; ask one of them to add you")
  if (deputy && !members.some((m) => m.lead && m.actor === me())) {
    throw new Refusal(403, "the deputy can do everything the lead can, so only the project lead or an administrator chooses who that is")
  }
}

function join(project: string, actor: string, role: string, lead: boolean, deputy = false) {
  mustBeInCharge(project, deputy)
  const members = open(project)
  const person = db.crew.find((c) => c.actor === actor)
  if (!person) throw new Refusal(404, "not found")
  if (lead && members.some((m) => m.lead)) throw new Refusal(422, "this project already has a lead; the lead moves with a handoff")
  const found = members.find((m) => m.actor === actor)
  if (found?.roles?.includes(role)) throw new Refusal(422, `${nameOf(actor)} already holds the role ${role} on this project`)
  if (deputy && found?.lead) throw new Refusal(422, `${nameOf(actor)} cannot be both the lead and the deputy`)
  const member = found ?? { actor, display_name: person.display_name, roles: [], lead: false, deputy: false, added_at: new Date().toISOString() }
  // The roster lists the deputy's authority among their roles too
  Object.assign(member, { roles: [...(member.roles ?? []), role, ...(deputy ? ["acting-lead"] : [])], lead: member.lead || lead, deputy: member.deputy || deputy })
  if (!found) members.push(member)
  return member
}

/** What a second person hears about somebody who left the Crew meanwhile */
const notOnCrew = (actor: string) => `${nameOf(actor)} is not on this project's Crew; somebody may have removed them already`

/** The lead cannot move to somebody who has left the Crew */
function mustReach(h: Handoff) {
  const complete = h.incoming_accepted_at && (h.outgoing_accepted_at || (h.editor_authorized_by && h.science_lead_authorized_by))
  if (complete && !db.participants[h.project ?? ""]?.some((m) => m.actor === h.to)) {
    throw new Refusal(422, `${notOnCrew(h.to ?? "")}. Cancel this handoff and start a new one`)
  }
  return !!complete
}

/** Records the viewer's acceptance on h, or refuses it */
function accept(h: Handoff) {
  const at = me() === h.from ? "outgoing_accepted_at" : me() === h.to ? "incoming_accepted_at" : undefined
  if (!at) throw new Refusal(422, `only ${nameOf(h.from ?? "")}, who leads now, and ${nameOf(h.to ?? "")}, who would lead next, can accept this handoff`)
  if (h[at]) throw new Refusal(422, "you already accepted this handoff")
  h[at] = new Date().toISOString()
}

/** Records that the viewer stands in for the current lead of h, or refuses it */
function authorize(h: Handoff) {
  const roles = db.participants[h.project ?? ""]?.find((m) => m.actor === me())?.roles ?? []
  const labelled = { editor: roles.includes("editor"), science: roles.includes("science-lead") }
  if (h.outgoing_accepted_at) throw new Refusal(422, `${nameOf(h.from ?? "")} has accepted, so nobody has to stand in`)
  if (me() === h.from) throw new Refusal(422, "you lead this project, so accept the handoff instead")
  if (me() === h.to) throw new Refusal(422, "you would lead next, so somebody else has to stand in for the current lead")
  if ([h.editor_authorized_by, h.science_lead_authorized_by].includes(me())) {
    throw new Refusal(422, "you already stood in for the current lead; the second person has to be somebody else")
  }
  if (!labelled.editor && !labelled.science) throw new Refusal(422, "only an editor and a science lead on this project's Crew can stand in for the current lead")
  // Anyone on the Crew can give a Crew role; on an investigation the login has to carry the role too
  const vouched = (group: string) => !investigations.has(h.project ?? "") || (db.me.groups ?? []).includes(group)
  const editor = labelled.editor && vouched("editors")
  const science = labelled.science && vouched("science-leads")
  if (!editor && !science) throw new Refusal(403, "your login does not carry the Editor or Science Lead role, so you cannot stand in for the current lead")
  if (editor && !h.editor_authorized_by) h.editor_authorized_by = me()
  else if (science && !h.science_lead_authorized_by) h.science_lead_authorized_by = me()
  else throw new Refusal(422, "somebody with your role on this project already stood in for the current lead")
}

/** Whether the viewer could take a step now, tried on a copy */
function may(step: (h: Handoff) => void, h: Handoff): Schemas["LeadHandoffAct"] {
  try {
    const after = { ...h }
    step(after)
    mustReach(after)
    return { allowed: true }
  } catch (refusal) {
    return { allowed: false, reason: (refusal as Refusal).message }
  }
}

/** One step of the handoff the viewer read. The lead moves once the next lead and either the current one or two stand-ins agreed. */
async function handoffStep(project: string, request: Request, step: (h: Handoff) => void) {
  const members = open(project)
  const { handoff: id } = (await request.json()) as Schemas["LeadHandoffStepInput"]
  const handoff = db.leadHandoffs[project]
  if (handoff?.id !== id) {
    throw new Refusal(409, handoff ? "this handoff is over and another one is under way; read that one before you answer it" : "this handoff was cancelled, so the lead stays as it was")
  }
  const after = { ...handoff }
  step(after)
  const complete = mustReach(after)
  Object.assign(handoff, after)
  if (complete) {
    handoff.state = "completed"
    for (const m of members) m.lead = m.actor === handoff.to
    delete db.leadHandoffs[project]
    record(project, `${nameOf(handoff.to ?? "")} took over the lead from ${nameOf(handoff.from ?? "")}`)
  }
  return HttpResponse.json(handoff)
}

function invitation(project: string, id: unknown) {
  open(project)
  const found = invitations[project]?.find((i) => String(i.id) === id)
  if (!found) throw new Refusal(404, `invitation ${id} of project ${project}: not found`)
  if (found.linked_actor) throw new Refusal(422, `${found.display_name} has already joined the Crew as ${nameOf(found.linked_actor)}`)
  return found
}

export const handlers = [
  http.get("/api/v1/projects/:id/participants", ({ params }) => {
    const project = String(params.id)
    return act(() => {
      const handoff = db.leadHandoffs[project]
      const lead_handoff = handoff && { ...handoff, accept: may(accept, handoff), authorize: may(authorize, handoff) }
      return HttpResponse.json({ participants: roster(project), lead_handoff, invitations: invitations[project] })
    })
  }),

  http.post("/api/v1/projects/:id/participants", ({ params, request }) => {
    const project = String(params.id)
    return act(async () => {
      const input = (await request.json()) as Schemas["AddCrewMemberInput"]
      const role = input.role || "member"
      const member = join(project, input.actor ?? "", role, input.lead ?? false, input.deputy ?? false)
      record(project, `${nameOf(me())} added ${nameOf(input.actor ?? "")} (${role})`)
      return HttpResponse.json(member, { status: 201 })
    })
  }),

  http.delete("/api/v1/projects/:id/participants/:actor", ({ params }) => {
    const project = String(params.id)
    return act(() => {
      const members = open(project)
      mustBeInCharge(project, !!members.find((m) => m.actor === params.actor)?.deputy && params.actor !== me())
      const at = members.findIndex((m) => m.actor === params.actor)
      if (at < 0) throw new Refusal(404, notOnCrew(String(params.actor)))
      const name = nameOf(String(params.actor))
      if (members[at].lead) throw new Refusal(422, `${name} leads this project; hand the lead off first, then remove them`)
      const owned = db.tasks.filter((t) => t.project === project && t.assignee === params.actor && !["merged", "completed", "released", "abandoned"].includes(t.state ?? ""))
      if (owned.length) {
        throw new Refusal(422, `${name} still owns open work on this project; give it to somebody else or finish it first: ${owned.map((t) => `task ${t.id} (${t.title})`).join(", ")}`)
      }
      members.splice(at, 1)
      record(project, `${nameOf(me())} removed ${name}`)
      return new HttpResponse(null, { status: 204 })
    })
  }),

  http.post("/api/v1/projects/:id/lead-handoff", ({ params, request }) => {
    const project = String(params.id)
    return act(async () => {
      mustBeInCharge(project)
      const members = open(project)
      const from = members.find((m) => m.lead)?.actor
      const { to = "" } = (await request.json()) as Schemas["RequestLeadHandoffInput"]
      if (!from) throw new Refusal(422, "this project has no lead to hand off; add someone to the Crew as lead instead")
      if (to === from) throw new Refusal(422, `${nameOf(to)} already leads this project`)
      if (db.leadHandoffs[project]) throw new Refusal(422, "a handoff of the lead is already under way; finish or cancel it first")
      if (!members.some((m) => m.actor === to)) throw new Refusal(422, `${notOnCrew(to)}. Add them to the Crew first`)
      const handoff: Schemas["LeadHandoff"] = { id: nextId(), project, from, to, state: "pending", requested_by: me(), requested_at: new Date().toISOString() }
      db.leadHandoffs[project] = handoff
      record(project, `${nameOf(me())} asked ${nameOf(to)} to take over the lead`)
      return HttpResponse.json(handoff, { status: 201 })
    })
  }),

  http.delete("/api/v1/projects/:id/lead-handoff", ({ params }) => {
    const project = String(params.id)
    return act(() => {
      open(project)
      const handoff = db.leadHandoffs[project]
      if (!handoff) throw new Refusal(404, `project ${project} has no pending lead handoff: not found`)
      if (![handoff.from, handoff.to, handoff.requested_by].includes(me())) {
        throw new Refusal(422, `only ${nameOf(handoff.from ?? "")}, ${nameOf(handoff.to ?? "")} or the person who asked for this handoff can cancel it`)
      }
      delete db.leadHandoffs[project]
      record(project, `${nameOf(me())} cancelled the handoff of the lead`)
      return new HttpResponse(null, { status: 204 })
    })
  }),

  http.post("/api/v1/projects/:id/lead-handoff/accept", ({ params, request }) => act(() => handoffStep(String(params.id), request, accept))),

  http.post("/api/v1/projects/:id/lead-handoff/authorize", ({ params, request }) => act(() => handoffStep(String(params.id), request, authorize))),

  http.post("/api/v1/projects/:id/invitations", ({ params, request }) => {
    const project = String(params.id)
    return act(async () => {
      mustBeInCharge(project)
      const input = (await request.json()) as { display_name: string; email: string; role: string }
      const name = input.display_name.trim()
      if (!name) throw new Refusal(422, "say who is invited: a name is missing")
      if (input.email && invitations[project]?.some((i) => i.email === input.email && !i.linked_actor)) {
        throw new Refusal(422, `${input.email} is already invited to this project`)
      }
      const invited: CrewInvitation = { id: nextId(), display_name: name, email: input.email || undefined, role: input.role || "member", invited_at: new Date().toISOString(), invited_by: me() }
      invitations[project] = [...(invitations[project] ?? []), invited]
      record(project, `${nameOf(me())} invited ${name} (${invited.role})`)
      return HttpResponse.json(invited, { status: 201 })
    })
  }),

  http.post("/api/v1/projects/:id/invitations/:inv/link", ({ params, request }) => {
    const project = String(params.id)
    return act(async () => {
      const found = invitation(project, params.inv)
      const { actor } = (await request.json()) as { actor: string }
      const member = join(project, actor, found.role ?? "member", false)
      Object.assign(found, { linked_actor: actor, linked_at: new Date().toISOString() })
      record(project, `${found.display_name} signed in as ${nameOf(actor)} and joined (${found.role})`)
      return HttpResponse.json(member)
    })
  }),

  http.delete("/api/v1/projects/:id/invitations/:inv", ({ params }) => {
    const project = String(params.id)
    return act(() => {
      mustBeInCharge(project)
      const found = invitation(project, params.inv)
      invitations[project] = invitations[project].filter((i) => i !== found)
      record(project, `${nameOf(me())} withdrew the invitation of ${found.display_name}`)
      return new HttpResponse(null, { status: 204 })
    })
  }),

  // The example keeps no assignment history, so it knows who has tasks now
  http.get("/api/v1/projects/:id/contributors", ({ params }) =>
    act(() => {
      roster(params.id)
      const tasks = new Map<string, number>()
      for (const t of db.tasks) if (t.project === params.id && t.assignee) tasks.set(t.assignee, (tasks.get(t.assignee) ?? 0) + 1)
      return HttpResponse.json({ contributors: [...tasks].map(([actor, n]) => ({ actor, display_name: nameOf(actor), tasks: n })) })
    }),
  ),

  http.get("/api/v1/projects/:id/crew-history", ({ params }) =>
    act(() => {
      roster(params.id)
      return HttpResponse.json({ history: history[String(params.id)] ?? [] })
    }),
  ),
]

export function reset() {
  for (const project of Object.keys(invitations)) delete invitations[project]
  for (const project of Object.keys(history)) delete history[project]
}
