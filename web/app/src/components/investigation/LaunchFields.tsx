import { type LaunchProposal, crewRoleLabel, formatDay } from "@/lib/investigation"
import { Fact } from "@/components/view/page"
import { useNames } from "./people"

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
