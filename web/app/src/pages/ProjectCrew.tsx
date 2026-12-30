import { useState } from "react"
import { useParams } from "@tanstack/react-router"
import { useCrewHistory, useInvitations } from "@/api/crew"
import { useAddCrewMember, useRemoveCrewMember } from "@/api/mutations"
import { useLeadHandoff, useProject, useProjectCrew } from "@/api/queries"
import { useProjectStage } from "@/api/stage"
import type { components } from "@/api/schema"
import { Invitations } from "@/components/crew/Invitations"
import { AskForHandoff, PendingHandoff } from "@/components/crew/LeadHandoff"
import { LazyDetails } from "@/components/investigation/LazyDetails"
import { Moment } from "@/components/investigation/Moment"
import { ActForm, PersonField, SelectField } from "@/components/investigation/fields"
import { Chip } from "@/components/view/chip"
import { Empty, Page, QueryPart, Section } from "@/components/view/page"
import { TwoStepButton } from "@/components/view/two-step-button"
import { CREW_ROLES, crewRoleLabel } from "@/lib/investigation"
import { isInvestigation } from "@/lib/signoffs"

type Member = components["schemas"]["CrewMember"]

/**
 * A project's Crew (WL-REQ-1802, WL-REQ-1605): who is on it and in which
 * roles, who leads and how the lead moves, and who is invited but cannot sign
 * in yet. A closed project's Crew stays to read.
 */
export function ProjectCrew() {
  const { projectId } = useParams({ from: "/projects/$projectId/crew" })
  const project = useProject(projectId)
  const stage = useProjectStage(projectId, isInvestigation(project.data))
  const roster = useProjectCrew(projectId)
  const closed = !!stage.data?.closed_at
  return (
    <Page title="Crew" tabTitle={project.data?.name ? `Crew: ${project.data.name}` : "Crew"}>
      {closed ? <p className="rounded-card bg-surface p-5">This project is closed. Its Crew stays here to read, and nobody can join or leave any more.</p> : null}
      <QueryPart query={roster} noun="the Crew">
        {(crew) => <Roster projectId={projectId} crew={crew} closed={closed} />}
      </QueryPart>
      <LazyDetails title="What changed on the Crew">{() => <History projectId={projectId} />}</LazyDetails>
    </Page>
  )
}

function Roster({ projectId, crew, closed }: { projectId: string; crew: Member[]; closed: boolean }) {
  const handoff = useLeadHandoff(projectId).data
  const invitations = useInvitations(projectId).data ?? []
  const lead = crew.find((m) => m.lead)
  // The lead first, then by name
  const members = [...crew].sort((a, b) => Number(b.lead) - Number(a.lead) || nameOf(a).localeCompare(nameOf(b)))
  return (
    <>
      {handoff && !closed ? <PendingHandoff projectId={projectId} handoff={handoff} crew={crew} /> : null}
      <Section title="Who is on it" count={crew.length}>
        {crew.length && !lead && !closed ? <p className="font-medium">Nobody leads this project yet. Add the lead below: only they move it from stage to stage.</p> : null}
        {crew.length ? (
          <ul aria-label="Crew members" className="flex flex-col rounded-card bg-surface px-5">
            {members.map((m) => (
              <MemberRow key={m.actor} projectId={projectId} member={m} closed={closed} />
            ))}
          </ul>
        ) : (
          <Empty>No Crew yet. Add the lead first.</Empty>
        )}
        {lead && !handoff && !closed ? <AskForHandoff projectId={projectId} crew={crew} lead={lead.actor ?? ""} /> : null}
      </Section>
      {closed ? null : <AddMember projectId={projectId} crew={crew} />}
      <Invitations projectId={projectId} invitations={invitations} closed={closed} />
    </>
  )
}

function nameOf(m: Member) {
  return m.display_name || (m.actor ?? "")
}

function MemberRow({ projectId, member, closed }: { projectId: string; member: Member; closed: boolean }) {
  const remove = useRemoveCrewMember(projectId)
  return (
    <li className="flex flex-wrap items-center justify-between gap-x-5 gap-y-2 border-t border-divider-line/25 py-3 first:border-t-0">
      <div className="flex min-w-0 flex-col gap-0.5">
        <p className="flex flex-wrap items-center gap-2">
          <span className="font-medium wrap-anywhere">{nameOf(member)}</span>
          {member.lead ? <Chip tone="info">Lead</Chip> : null}
        </p>
        <p className="text-text-primary/75">{(member.roles ?? []).map(crewRoleLabel).join(", ")}</p>
      </div>
      {closed || member.lead ? null : (
        <TwoStepButton variant="outline" confirm={`Remove ${nameOf(member)} from the Crew`} onConfirm={() => remove.mutateAsync(member.actor ?? "")}>
          Remove
        </TwoStepButton>
      )}
    </li>
  )
}

/** Puts a signed-in person on the Crew, or gives someone on it one more role */
function AddMember({ projectId, crew }: { projectId: string; crew: Member[] }) {
  const add = useAddCrewMember(projectId)
  const leadless = !crew.some((m) => m.lead)
  const [actor, setActor] = useState("")
  const [role, setRole] = useState("member")
  const [lead, setLead] = useState(false)
  const [checked, setChecked] = useState(false)
  const member = crew.find((m) => m.actor === actor)
  const has = !!member?.roles?.includes(role)
  return (
    <Section title="Add someone">
      <div className="max-w-xl">
        <ActForm
          label="Add someone to the Crew"
          submit={member ? "Add this role" : "Add to the Crew"}
          pending={add.isPending}
          error={add.error}
          onSubmit={() => {
            setChecked(true)
            if (!actor || has) return
            add.mutate(
              { actor, role, lead: leadless && lead },
              {
                onSuccess: () => {
                  setActor("")
                  setRole("member")
                  setLead(false)
                  setChecked(false)
                },
              },
            )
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
          {leadless ? (
            <label className="flex w-fit cursor-pointer items-center gap-2">
              <input type="checkbox" checked={lead} onChange={(e) => setLead(e.target.checked)} className="size-4 accent-primary dark:accent-highlight" />
              They lead the project
            </label>
          ) : null}
        </ActForm>
      </div>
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
