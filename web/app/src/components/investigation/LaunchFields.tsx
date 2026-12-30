import { Button } from "@/components/ui/button"
import { CREW_ROLES, type LaunchProposal, type PlanErrors, crewRoleLabel, formatDay } from "@/lib/investigation"
import { Fact } from "@/components/view/page"
import { PersonField, SelectField, TextField } from "./fields"
import { useNames } from "./people"

/** The project an idea becomes: its key, name, people and two dates */
export function LaunchFields({ plan, onChange, errors }: { plan: LaunchProposal; onChange: (plan: LaunchProposal) => void; errors: PlanErrors }) {
  const set = (patch: Partial<LaunchProposal>) => onChange({ ...plan, ...patch })
  const crew = plan.crew ?? []
  const setMember = (at: number, patch: Partial<(typeof crew)[number]>) => set({ crew: crew.map((m, i) => (i === at ? { ...m, ...patch } : m)) })
  return (
    <fieldset className="flex min-w-0 flex-col gap-4 rounded-card border border-divider-line/40 p-4 md:p-5">
      <legend className="px-2 text-base font-medium">The project</legend>
      <div className="grid gap-4 md:grid-cols-3">
        <TextField
          className="md:col-span-2"
          label="Project name"
          hint="People see it in every list."
          value={plan.name ?? ""}
          onChange={(name) => set({ name })}
          error={errors.name}
        />
        <TextField
          label="Project key"
          hint="Short, in capitals. It starts every task number, like RENT-12."
          value={plan.key ?? ""}
          onChange={(key) => set({ key: key.toUpperCase() })}
          error={errors.key}
        />
      </div>
      <div className="grid gap-4 md:grid-cols-3">
        <PersonField
          label="Lead"
          hint="Moves the project from stage to stage."
          value={plan.lead ?? ""}
          onChange={(lead) => set({ lead, crew: crew.filter((m) => m.actor !== lead) })}
          error={errors.lead}
        />
        <TextField label="Internal review done by" hint="Data, analysis, methodology, report." type="date" value={plan.review_due ?? ""} onChange={(review_due) => set({ review_due })} error={errors.review_due} />
        <TextField label="Published by" hint="The story is out." type="date" min={plan.review_due} value={plan.publication_due ?? ""} onChange={(publication_due) => set({ publication_due })} error={errors.publication_due} />
      </div>
      <fieldset className="flex min-w-0 flex-col gap-3">
        <legend className="mb-1.5 text-sm font-medium">The rest of the Crew</legend>
        <p className="text-13 text-text-primary/75">Everyone who will work on it. You can add more people later.</p>
        {crew.map((m, i) => (
          <div key={i} role="group" aria-label={`Crew member ${i + 1}`} className="grid items-end gap-2.5 md:grid-cols-[1fr_1fr_auto]">
            <PersonField
              label="Person"
              value={m.actor ?? ""}
              except={[plan.lead ?? "", ...crew.filter((_, at) => at !== i).map((x) => x.actor ?? "")]}
              onChange={(actor) => setMember(i, { actor })}
              error={errors.crew && !m.actor ? errors.crew : undefined}
            />
            <SelectField label="Role" value={m.role ?? "member"} options={CREW_ROLES} onChange={(role) => setMember(i, { role })} />
            <Button type="button" variant="outline" className="mb-1.5 px-4" onClick={() => set({ crew: crew.filter((_, at) => at !== i) })}>
              Remove<span className="sr-only"> crew member {i + 1}</span>
            </Button>
          </div>
        ))}
        <div>
          <Button type="button" variant="outline" className="px-4" onClick={() => set({ crew: [...crew, { actor: "", role: "member" }] })}>
            Add a person
          </Button>
        </div>
      </fieldset>
    </fieldset>
  )
}

/** The project plan to read, as the two approvers see it */
export function LaunchSummary({ plan }: { plan: LaunchProposal }) {
  const name = useNames()
  const crew = (plan.crew ?? []).filter((m) => m.actor !== plan.lead)
  const leadRole = plan.crew?.find((m) => m.actor === plan.lead)?.role
  return (
    <div className="flex flex-col gap-3 rounded-card bg-surface p-5">
      <p className="text-base font-medium">
        {plan.name} <span className="font-normal text-text-primary/75">({plan.key})</span>
      </p>
      <div className="flex flex-wrap gap-x-6 gap-y-1.5">
        <Fact label="Lead">
          {name(plan.lead ?? "")}
          {leadRole && leadRole !== "member" ? `, ${crewRoleLabel(leadRole)}` : ""}
        </Fact>
        <Fact label="Internal review done by">{formatDay(plan.review_due ?? "")}</Fact>
        <Fact label="Published by">{formatDay(plan.publication_due ?? "")}</Fact>
      </div>
      {crew.length ? (
        <ul aria-label="Crew" className="flex flex-wrap gap-x-6 gap-y-1.5">
          {crew.map((m) => (
            <li key={m.actor}>
              {name(m.actor ?? "")} <span className="text-text-primary/75">{crewRoleLabel(m.role ?? "member")}</span>
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-text-primary/75">Nobody else is on the Crew yet.</p>
      )}
    </div>
  )
}
