import { type ReactNode, useState } from "react"
import { useAcceptHandoff, useAuthorizeHandoff } from "@/api/crew"
import { useCancelLeadHandoff, useRequestLeadHandoff } from "@/api/mutations"
import { useMe, useProject } from "@/api/queries"
import type { components } from "@/api/schema"
import { Moment } from "@/components/investigation/Moment"
import { More } from "@/components/investigation/More"
import { ActForm, Refused, SelectField } from "@/components/investigation/fields"
import { useNames } from "@/components/investigation/people"
import { Chip } from "@/components/view/chip"
import { TwoStepButton } from "@/components/view/two-step-button"
import { isInvestigation } from "@/lib/signoffs"

type Handoff = components["schemas"]["LeadHandoff"]
type Member = components["schemas"]["CrewMember"]

/** Asks for the lead to move to someone else on the Crew */
export function AskForHandoff({ projectId, crew, lead }: { projectId: string; crew: Member[]; lead: string }) {
  const name = useNames()
  const ask = useRequestLeadHandoff(projectId)
  const [to, setTo] = useState("")
  const [checked, setChecked] = useState(false)
  const others = crew.filter((m) => m.actor !== lead)
  return (
    <More title="Hand the lead to someone else">
      {others.length === 0 ? (
        <p>Nobody else is on the Crew yet. Add the next lead below first.</p>
      ) : (
        <ActForm
          label="Hand off the lead"
          submit="Ask them"
          pending={ask.isPending}
          error={ask.error}
          onSubmit={() => {
            setChecked(true)
            if (to) ask.mutate(to)
          }}
        >
          <SelectField
            label="Who takes over the lead?"
            hint={`Nothing changes until both agree: ${name(lead)} and the person you pick.`}
            placeholder="Pick a person"
            value={to}
            onChange={setTo}
            options={others.map((m) => ({ value: m.actor ?? "", label: m.display_name || (m.actor ?? "") }))}
            error={checked && !to ? "Pick who takes over." : undefined}
          />
        </ActForm>
      )}
    </More>
  )
}

/**
 * A handoff of the lead under way (WL-REQ-1605). The lead moves when the next
 * lead has agreed, and either the current one has or, when they cannot
 * answer, an Editor and a Science Lead of the Crew stand in for them.
 */
export function PendingHandoff({ projectId, handoff, crew }: { projectId: string; handoff: Handoff; crew: Member[] }) {
  const { id: me = "", groups } = useMe()
  const staged = isInvestigation(useProject(projectId).data)
  const name = useNames()
  const accept = useAcceptHandoff(projectId)
  const authorize = useAuthorizeHandoff(projectId)
  const cancel = useCancelLeadHandoff(projectId)
  const from = handoff.from ?? ""
  const to = handoff.to ?? ""
  const editor = handoff.editor_authorized_by
  const science = handoff.science_lead_authorized_by
  const roles = crew.find((m) => m.actor === me)?.roles ?? []
  // On an investigation a Crew role is not enough: the login has to carry it too
  const speaksAs = (role: string, group: string) => roles.includes(role) && (!staged || !groups || groups.includes(group))
  // Two different people, never the next lead; the current one simply agrees
  const standsIn =
    !handoff.outgoing_accepted_at &&
    ![from, to, editor, science].includes(me) &&
    ((speaksAs("editor", "editors") && !editor) || (speaksAs("science-lead", "science-leads") && !science))
  const takes = me === to && !handoff.incoming_accepted_at
  const handsOver = me === from && !handoff.outgoing_accepted_at
  // A refused act says so itself, unless the refresh after it took its button away
  const refused = takes || handsOver || standsIn ? null : (accept.error ?? authorize.error)
  return (
    <section aria-label="Handoff of the lead" className="flex min-w-0 flex-col gap-4 rounded-card border-l-4 border-highlight bg-surface p-5">
      <h2 className="text-lg font-medium">
        {name(to)} is asked to take over the lead from {name(from)}
      </h2>
      <ul className="flex flex-col gap-2.5">
        <Consent who={name(to)} at={handoff.incoming_accepted_at}>
          takes the lead
        </Consent>
        {editor && science && !handoff.outgoing_accepted_at ? null : (
          <Consent who={name(from)} at={handoff.outgoing_accepted_at}>
            hands it over
          </Consent>
        )}
        {editor || science ? (
          <>
            <Consent who={editor ? name(editor) : "An Editor"} agreed={!!editor}>
              stands in for {name(from)}
            </Consent>
            <Consent who={science ? name(science) : "A Science Lead"} agreed={!!science}>
              stands in for {name(from)}
            </Consent>
          </>
        ) : null}
      </ul>
      <Refused error={refused} />
      {takes ? (
        <div className="flex flex-col items-start gap-2">
          <p>The lead answers for the project: they move it from stage to stage and close it.</p>
          <TwoStepButton confirm="Take the lead of this project" onConfirm={() => accept.mutateAsync(undefined)}>
            Take the lead
          </TwoStepButton>
        </div>
      ) : null}
      {handsOver ? (
        <div>
          <TwoStepButton confirm={`Hand the lead to ${name(to)}`} onConfirm={() => accept.mutateAsync(undefined)}>
            Hand over the lead
          </TwoStepButton>
        </div>
      ) : null}
      {handoff.outgoing_accepted_at ? null : standsIn ? (
        <div className="flex flex-col items-start gap-2">
          <p>If {name(from)} cannot answer, an Editor and a Science Lead of this Crew can agree in their place. You are one of them.</p>
          <TwoStepButton variant="outline" confirm={`Stand in for ${name(from)} and agree`} onConfirm={() => authorize.mutateAsync(undefined)}>
            Agree in their place
          </TwoStepButton>
        </div>
      ) : (
        <p className="text-text-primary/75">
          If {name(from)} cannot answer, an Editor and a Science Lead of this Crew can agree in their place, two different people and neither of them {name(to)}.
        </p>
      )}
      {[from, to, handoff.requested_by].includes(me) ? (
        <div>
          <TwoStepButton variant="outline" confirm="Cancel this handoff" onConfirm={() => cancel.mutateAsync()}>
            Cancel the handoff
          </TwoStepButton>
        </div>
      ) : (
        <p className="text-text-primary/75">
          {[...new Set([name(from), name(to), ...(handoff.requested_by ? [name(handoff.requested_by)] : [])])].join(", ").replace(/, ([^,]*)$/, " or $1")} can cancel it.
        </p>
      )}
    </section>
  )
}

function Consent({ who, at, agreed = !!at, children }: { who: string; at?: string | null; agreed?: boolean; children: ReactNode }) {
  return (
    <li className="flex flex-wrap items-center gap-x-2 gap-y-1">
      <Chip tone={agreed ? "good" : "warn"}>{agreed ? "Agreed" : "Waiting"}</Chip>
      <span>
        <span className="font-medium">{who}</span> {children}
        {at ? (
          <>
            , <Moment value={at} />
          </>
        ) : null}
      </span>
    </li>
  )
}
