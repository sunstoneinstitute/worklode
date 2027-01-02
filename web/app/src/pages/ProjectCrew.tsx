import { useState } from "react"
import { useParams } from "@tanstack/react-router"
import { useContributors, useCrewHistory, useInvitations } from "@/api/crew"
import { useAddCrewMember, useRemoveCrewMember } from "@/api/mutations"
import { useLeadHandoff, useMe, useProject, useProjectCrew } from "@/api/queries"
import { useProjectClosed } from "@/api/stage"
import type { components } from "@/api/schema"
import { Invitations, Outsiders } from "@/components/crew/Invitations"
import { AskForHandoff, PendingHandoff } from "@/components/crew/LeadHandoff"
import { LazyDetails } from "@/components/investigation/LazyDetails"
import { Moment } from "@/components/investigation/Moment"
import { ActForm, PersonField, SelectField } from "@/components/investigation/fields"
import { Chip } from "@/components/view/chip"
import { KeepRefusals } from "@/components/view/kept-refusal"
import { Empty, Page, QueryPart, Section } from "@/components/view/page"
import { TwoStepButton } from "@/components/view/two-step-button"
import { CREW_ROLES, crewRoleLabel, list } from "@/lib/investigation"
import { isInvestigation } from "@/lib/signoffs"
import { shortProjectName } from "@/lib/words"

type Member = components["schemas"]["CrewMember"]

/** What the roster lists among a deputy's roles; the page marks the person instead */
const DEPUTY_ROLE = "acting-lead"

/**
 * A project's Crew (WL-REQ-1802, WL-REQ-1605): who is on it and in which
 * roles, who leads, who is the deputy and how the lead moves, who is invited
 * but cannot sign in yet, and who helps from outside. A closed project's Crew
 * stays to read.
 */
export function ProjectCrew() {
  const { projectId } = useParams({ from: "/projects/$projectId/crew" })
  const project = useProject(projectId)
  const roster = useProjectCrew(projectId)
  const closed = useProjectClosed(projectId)
  return (
    <Page title="Crew" tabTitle={project.data?.name ? `${shortProjectName(project.data.name)}: Crew` : undefined}>
      {closed ? <p className="rounded-card bg-surface p-5">This project is closed. Its Crew stays here to read, and nobody can join or leave any more.</p> : null}
      <QueryPart query={roster} noun="the Crew">
        {(crew) => <Roster projectId={projectId} crew={crew} closed={closed} staged={isInvestigation(project.data)} />}
      </QueryPart>
      <LazyDetails title="What changed on the Crew">{() => <History projectId={projectId} />}</LazyDetails>
    </Page>
  )
}

function Roster({ projectId, crew, closed, staged }: { projectId: string; crew: Member[]; closed: boolean; staged: boolean }) {
  const me = useMe()
  const handoff = useLeadHandoff(projectId).data
  const invitations = useInvitations(projectId).data ?? []
  const lead = crew.find((m) => m.lead)
  const deputy = crew.find((m) => m.deputy)
  // An investigation's Crew decides who joins it, and its lead who the deputy is; elsewhere anyone may
  const inCharge = !staged || !me.id || !!me.admin
  const readOnly = closed || !(inCharge || crew.some((m) => m.actor === me.id))
  const picksDeputy = inCharge || (!!lead && lead.actor === me.id)
  // The lead first, then by name
  const members = [...crew].sort((a, b) => Number(b.lead) - Number(a.lead) || nameOf(a).localeCompare(nameOf(b)))
  return (
    <>
      <KeepRefusals>{handoff && !closed ? <PendingHandoff projectId={projectId} handoff={handoff} left={!crew.some((m) => m.actor === handoff.to)} /> : null}</KeepRefusals>
      <Section title="Who is on it" count={crew.length}>
        {readOnly && !closed ? (
          <p className="text-text-primary/75">Only the people on this Crew change it. Ask {crew.length ? list(lead ? [nameOf(lead)] : ["one of them"]) : "an administrator"} to add you.</p>
        ) : null}
        {crew.length && !lead && !closed ? <p className="font-medium">Nobody leads this project yet. Add the lead below: only they move it from stage to stage.</p> : null}
        {crew.length ? (
          <KeepRefusals>
            <ul aria-label="Crew members" className="flex flex-col rounded-card bg-surface px-5">
              {members.map((m) => (
                <MemberRow
                  key={m.actor}
                  projectId={projectId}
                  member={m}
                  removable={!readOnly && !m.lead && (!m.deputy || picksDeputy || m.actor === me.id)}
                />
              ))}
            </ul>
          </KeepRefusals>
        ) : (
          <Empty>No Crew yet. Add the lead first.</Empty>
        )}
        {deputy && !closed ? (
          <p>
            {nameOf(deputy)} is the deputy, and can do everything {lead ? nameOf(lead) : "the lead"} can: move the project from stage to stage, and close it.
          </p>
        ) : null}
        <KeepRefusals>{lead && !handoff && !readOnly ? <AskForHandoff projectId={projectId} crew={crew} lead={lead.actor ?? ""} /> : null}</KeepRefusals>
      </Section>
      <KeepRefusals>{readOnly ? null : <AddMember projectId={projectId} crew={crew} offerDeputy={picksDeputy && !!lead && !deputy} />}</KeepRefusals>
      <KeepRefusals>
        <Invitations projectId={projectId} invitations={invitations.filter((i) => i.email)} readOnly={readOnly} />
      </KeepRefusals>
      <KeepRefusals>
        <Outsiders projectId={projectId} people={invitations.filter((i) => !i.email)} readOnly={readOnly} />
      </KeepRefusals>
      <AlsoWorked projectId={projectId} crew={crew} />
    </>
  )
}

function nameOf(m: Member) {
  return m.display_name || (m.actor ?? "")
}

function MemberRow({ projectId, member, removable }: { projectId: string; member: Member; removable: boolean }) {
  const remove = useRemoveCrewMember(projectId)
  return (
    <li className="flex flex-wrap items-center justify-between gap-x-5 gap-y-2 border-t border-divider-line/25 py-3 first:border-t-0">
      <div className="flex min-w-0 flex-col gap-0.5">
        <p className="flex flex-wrap items-center gap-2">
          <span className="font-medium wrap-anywhere">{nameOf(member)}</span>
          {member.lead ? <Chip tone="info">Lead</Chip> : null}
          {member.deputy ? <Chip>Deputy</Chip> : null}
        </p>
        <p className="text-text-primary/75">{(member.roles ?? []).filter((r) => r !== DEPUTY_ROLE).map(crewRoleLabel).join(", ")}</p>
      </div>
      {!removable ? null : (
        <TwoStepButton variant="outline" confirm={`Remove ${nameOf(member)} from the Crew`} onConfirm={() => remove.mutateAsync(member.actor ?? "")}>
          Remove
        </TwoStepButton>
      )}
    </li>
  )
}

/** Puts a signed-in person on the Crew, or gives someone on it one more role */
function AddMember({ projectId, crew, offerDeputy }: { projectId: string; crew: Member[]; offerDeputy: boolean }) {
  const add = useAddCrewMember(projectId)
  const leadless = !crew.some((m) => m.lead)
  const [actor, setActor] = useState("")
  const [role, setRole] = useState("member")
  const [lead, setLead] = useState(false)
  const [deputy, setDeputy] = useState(false)
  const [checked, setChecked] = useState(false)
  const member = crew.find((m) => m.actor === actor)
  const has = !!member?.roles?.includes(role)
  const asDeputy = offerDeputy && !member?.lead
  return (
    <Section title="Add someone">
      <div className="max-w-xl">
        <ActForm
          label="Add someone to the Crew"
          submit={member ? "Add this role" : "Add to the Crew"}
          pending={add.isPending}
          onSubmit={() => {
            setChecked(true)
            if (!actor || has) return
            return add.mutateAsync({ actor, role, lead: leadless && lead, ...(asDeputy && deputy ? { deputy } : {}) }).then(() => {
              setActor("")
              setRole("member")
              setLead(false)
              setDeputy(false)
              setChecked(false)
            })
          }}
        >
          <p>Someone who is on the Crew already gets one more role.</p>
          <div className="grid gap-4 md:grid-cols-2">
            <PersonField
              label="Person"
              value={actor}
              onChange={setActor}
              error={checked && !actor ? "Pick who joins the Crew." : undefined}
            />
            <SelectField
              label="Role"
              value={role}
              onChange={setRole}
              options={CREW_ROLES}
              error={checked && has && member ? `${nameOf(member)} already has this role. Pick another one.` : undefined}
            />
          </div>
          {leadless ? <Tick label="They lead the project" checked={lead} onChange={setLead} /> : null}
          {asDeputy ? <Tick label="They are the lead's deputy, and can do everything the lead can" checked={deputy} onChange={setDeputy} /> : null}
        </ActForm>
      </div>
    </Section>
  )
}

function Tick({ label, checked, onChange }: { label: string; checked: boolean; onChange: (checked: boolean) => void }) {
  return (
    <label className="flex w-fit cursor-pointer items-center gap-2">
      <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} className="size-4 shrink-0 accent-primary dark:accent-highlight" />
      {label}
    </label>
  )
}

/** People who had tasks here and are not on the Crew any more: their work still counts */
function AlsoWorked({ projectId, crew }: { projectId: string; crew: Member[] }) {
  const people = (useContributors(projectId).data ?? []).filter((c) => !crew.some((m) => m.actor === c.actor))
  if (!people.length) return null
  return (
    <Section title="Also worked on it" count={people.length}>
      <p>
        {list(people.map((c) => `${c.display_name || c.actor} (${c.tasks} ${c.tasks === 1 ? "task" : "tasks"})`))}. They had tasks in this project and are not on its Crew.
      </p>
    </Section>
  )
}

/** Who joined, left and led */
function History({ projectId }: { projectId: string }) {
  return (
    <QueryPart query={useCrewHistory(projectId)} noun="the changes">
      {(entries) =>
        entries.length ? (
          <ol className="flex flex-col gap-2">
            {entries.map((e) => (
              <li key={e.event}>
                {e.text}, <Moment value={e.at} />
              </li>
            ))}
          </ol>
        ) : (
          <Empty>Nothing has changed yet.</Empty>
        )
      }
    </QueryPart>
  )
}
