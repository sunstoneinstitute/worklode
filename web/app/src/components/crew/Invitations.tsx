import { useState } from "react"
import { type CrewInvitation, useInvite, useLinkInvitation, useWithdrawInvitation } from "@/api/crew"
import { serverErrors } from "@/api/intake"
import { Moment } from "@/components/investigation/Moment"
import { More } from "@/components/investigation/More"
import { ActForm, PersonField, SelectField, TextField } from "@/components/investigation/fields"
import { useNames } from "@/components/investigation/people"
import { Section } from "@/components/view/page"
import { TwoStepButton } from "@/components/view/two-step-button"
import { CREW_ROLES, crewRoleLabel } from "@/lib/investigation"

/**
 * People who belong on the Crew but cannot sign in yet (WL-REQ-1605). Until
 * they do they own no work and decide nothing; then someone says who they are.
 */
export function Invitations({ projectId, invitations, closed }: { projectId: string; invitations: CrewInvitation[]; closed: boolean }) {
  const waiting = invitations.filter((i) => !i.linked_actor)
  if (closed && !waiting.length) return null
  return (
    <Section title="Invited, not signed in yet" count={waiting.length}>
      {waiting.length ? (
        <ul className="flex flex-col gap-3">
          {waiting.map((i) => (
            <Invitation key={i.id} projectId={projectId} invitation={i} closed={closed} />
          ))}
        </ul>
      ) : null}
      {closed ? null : <Invite projectId={projectId} />}
    </Section>
  )
}

function Invitation({ projectId, invitation: i, closed }: { projectId: string; invitation: CrewInvitation; closed: boolean }) {
  const name = useNames()
  const link = useLinkInvitation(projectId)
  const withdraw = useWithdrawInvitation(projectId)
  const [actor, setActor] = useState("")
  const [checked, setChecked] = useState(false)
  return (
    <li className="flex min-w-0 flex-col gap-3 rounded-card bg-surface p-5">
      <div className="flex flex-col gap-1">
        <p className="wrap-anywhere">
          <span className="font-medium">{i.display_name}</span>
          {i.email ? `, ${i.email}` : ""}
        </p>
        <p className="text-text-primary/75">
          {crewRoleLabel(i.role ?? "member")}. Invited{i.invited_by ? ` by ${name(i.invited_by)}` : ""}, <Moment value={i.invited_at} />
        </p>
      </div>
      {closed ? null : (
        <>
          <More title="They have signed in">
            <ActForm
              label={`Add ${i.display_name} to the Crew`}
              submit="Add them to the Crew"
              pending={link.isPending}
              error={link.error}
              onSubmit={() => {
                setChecked(true)
                if (actor) link.mutate({ invitation: i.id ?? 0, actor })
              }}
            >
              <PersonField
                label="Who are they in Worklode?"
                hint={`They join as ${crewRoleLabel(i.role ?? "member")}. Someone who has signed in at least once is in this list.`}
                value={actor}
                onChange={setActor}
                error={checked && !actor ? "Pick the person this invitation was for." : undefined}
              />
            </ActForm>
          </More>
          <div>
            <TwoStepButton variant="outline" confirm={`Withdraw the invitation of ${i.display_name}`} onConfirm={() => withdraw.mutateAsync(i.id ?? 0)}>
              Withdraw the invitation
            </TwoStepButton>
          </div>
        </>
      )}
    </li>
  )
}

const EMPTY = { display_name: "", email: "", role: "member" }

function Invite({ projectId }: { projectId: string }) {
  const invite = useInvite(projectId)
  const [person, setPerson] = useState(EMPTY)
  const [checked, setChecked] = useState(false)
  const errors = serverErrors(invite.error)
  const missing = !person.display_name.trim()
  return (
    <More title="Invite someone who has never signed in">
      <ActForm
        label="Invite someone"
        submit="Invite them"
        pending={invite.isPending}
        error={invite.error}
        onSubmit={() => {
          setChecked(true)
          if (missing) return
          invite.mutate(
            { ...person, display_name: person.display_name.trim(), email: person.email.trim() },
            {
              onSuccess: () => {
                setPerson(EMPTY)
                setChecked(false)
              },
            },
          )
        }}
      >
        <p>This keeps their place on the Crew. Worklode does not write to them, so tell them yourself to sign in.</p>
        <TextField
          label="Name"
          value={person.display_name}
          onChange={(display_name) => setPerson({ ...person, display_name })}
          error={checked && missing ? "Write the name of the person you invite." : errors.display_name}
        />
        <TextField label="Email (optional)" value={person.email} onChange={(email) => setPerson({ ...person, email })} error={errors.email} />
        <SelectField label="Role" value={person.role} options={CREW_ROLES} onChange={(role) => setPerson({ ...person, role })} />
      </ActForm>
    </More>
  )
}
