import { type ReactNode, useState } from "react"
import { type CrewInvitation, useInvite, useLinkInvitation, useWithdrawInvitation } from "@/api/crew"
import { serverErrors } from "@/api/intake"
import { Moment } from "@/components/investigation/Moment"
import { More } from "@/components/investigation/More"
import { ActForm, PersonField, SelectField, TextField } from "@/components/investigation/fields"
import { useNames } from "@/components/investigation/people"
import { KeepRefusals } from "@/components/view/kept-refusal"
import { Section } from "@/components/view/page"
import { TwoStepButton } from "@/components/view/two-step-button"
import { CREW_ROLES, crewRoleLabel } from "@/lib/investigation"

/**
 * People who belong on the Crew but cannot sign in yet (WL-REQ-1605). Until
 * they do they own no work and decide nothing; then someone says who they are.
 */
export function Invitations({ projectId, invitations, readOnly }: { projectId: string; invitations: CrewInvitation[]; readOnly: boolean }) {
  return (
    <People title="Invited, not signed in yet" people={invitations} readOnly={readOnly}>
      {(i) => (
        <Person key={i.id} projectId={projectId} person={i} readOnly={readOnly} added="Invited" withdraw="Withdraw the invitation" confirm={`Withdraw the invitation of ${i.display_name}`} />
      )}
      <AddPerson
        projectId={projectId}
        title="Invite someone who has never signed in"
        label="Invite someone"
        submit="Invite them"
        missing="Write the name of the person you invite."
        byEmail
      >
        This keeps their place on the Crew. Worklode does not write to them, so tell them yourself to sign in.
      </AddPerson>
    </People>
  )
}

/**
 * People who help from outside and are known by name only: an invitation
 * without an email. They have no login, own no work and sign nothing off.
 */
export function Outsiders({ projectId, people, readOnly }: { projectId: string; people: CrewInvitation[]; readOnly: boolean }) {
  return (
    <People title="Contributors from outside" people={people} readOnly={readOnly}>
      {(i) => (
        <Person key={i.id} projectId={projectId} person={i} readOnly={readOnly} added="Added" withdraw="Remove" confirm={`Remove ${i.display_name} from the project`} />
      )}
      <AddPerson
        projectId={projectId}
        title="Add someone from outside"
        label="Add a contributor from outside"
        submit="Add them"
        missing="Write the name of the person who helps."
      >
        Someone who helps with the project and has no login here: a source, a freelancer, a partner. Their name is kept with the project. They own no tasks and sign nothing off.
      </AddPerson>
    </People>
  )
}

/** Everyone in `people` who has not joined yet, and the form that adds one more; nothing when there is neither */
function People({ title, people, readOnly, children: [row, form] }: { title: string; people: CrewInvitation[]; readOnly: boolean; children: [(i: CrewInvitation) => ReactNode, ReactNode] }) {
  const waiting = people.filter((i) => !i.linked_actor)
  if (readOnly && !waiting.length) return null
  return (
    <Section title={title} count={waiting.length}>
      <KeepRefusals>{waiting.length ? <ul className="flex flex-col gap-3">{waiting.map(row)}</ul> : null}</KeepRefusals>
      {readOnly ? null : form}
    </Section>
  )
}

function Person({
  projectId,
  person: i,
  readOnly,
  added,
  withdraw: withdrawLabel,
  confirm,
}: {
  projectId: string
  person: CrewInvitation
  readOnly: boolean
  /** "Invited" or "Added": what happened to them, and when */
  added: string
  withdraw: string
  confirm: string
}) {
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
          {crewRoleLabel(i.role ?? "member")}. {added}
          {i.invited_by ? ` by ${name(i.invited_by)}` : ""}, <Moment value={i.invited_at} />
        </p>
      </div>
      {readOnly ? null : (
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
                error={checked && !actor ? `Pick who ${i.display_name} is.` : undefined}
              />
            </ActForm>
          </More>
          <div>
            <TwoStepButton variant="outline" confirm={confirm} onConfirm={() => withdraw.mutateAsync(i.id ?? 0)}>
              {withdrawLabel}
            </TwoStepButton>
          </div>
        </>
      )}
    </li>
  )
}

const EMPTY = { display_name: "", email: "", role: "member" }

function AddPerson({
  projectId,
  title,
  label,
  submit,
  missing,
  byEmail = false,
  children,
}: {
  projectId: string
  title: string
  label: string
  submit: string
  /** What the name field says when it is empty */
  missing: string
  /** Someone who will sign in later is told from a contributor by their email */
  byEmail?: boolean
  children: ReactNode
}) {
  const invite = useInvite(projectId)
  const [person, setPerson] = useState(EMPTY)
  const [checked, setChecked] = useState(false)
  const errors = serverErrors(invite.error)
  const noName = !person.display_name.trim()
  const noEmail = byEmail && !person.email.trim()
  return (
    <More title={title}>
      <ActForm
        label={label}
        submit={submit}
        pending={invite.isPending}
        error={invite.error}
        onSubmit={() => {
          setChecked(true)
          if (noName || noEmail) return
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
        <p>{children}</p>
        <TextField
          label="Name"
          value={person.display_name}
          onChange={(display_name) => setPerson({ ...person, display_name })}
          error={checked && noName ? missing : errors.display_name}
        />
        {byEmail ? (
          <TextField
            label="Email"
            hint="The address they will sign in with."
            value={person.email}
            onChange={(email) => setPerson({ ...person, email })}
            error={checked && noEmail ? "Write the email address they will sign in with. For someone who only helps, add a contributor from outside." : errors.email}
          />
        ) : null}
        <SelectField label="Role" value={person.role} options={CREW_ROLES} onChange={(role) => setPerson({ ...person, role })} />
      </ActForm>
    </More>
  )
}
