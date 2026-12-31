import { Link } from "@tanstack/react-router"
import type { Deliverable } from "@/api/planning"
import { linkClass } from "@/components/view/app-link"
import { Chip } from "@/components/view/chip"
import { sentence } from "@/lib/investigation"
import { type ProjectStage, liveOf, opensIn, plainReason, standing, versionLabel } from "@/lib/signoffs"

/**
 * How far one deliverable of an investigation is, in a line: its current
 * version, its sign-offs, and the first thing that keeps it from being
 * published. The link leads to its card on the Overview, where people act.
 */
export function DeliverableStanding({ projectId, deliverable, stage }: { projectId: string; deliverable: Deliverable; stage: ProjectStage }) {
  const gate = stage.deliverables?.find((g) => g.deliverable === deliverable.id)
  if (!gate) return null
  const { tone, label } = standing(gate, liveOf(deliverable), opensIn(gate, stage))
  const reason = gate.published ? undefined : gate.reasons?.[0]
  return (
    <div className="flex flex-col items-start gap-1.5">
      <p className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
        {gate.version ? <span>{sentence(versionLabel(gate.version), "")}</span> : null}
        <Chip tone={tone}>{label}</Chip>
        {gate.published && gate.impact?.length ? <Chip tone="bad">Approval in doubt</Chip> : null}
      </p>
      {reason ? <p className="max-w-prose wrap-anywhere">{plainReason(reason)}</p> : null}
      <Link
        to="/projects/$projectId"
        params={{ projectId }}
        hash={`deliverable-${deliverable.id}`}
        aria-label={`See versions and sign-offs of ${deliverable.name}`}
        className={linkClass}
      >
        See versions and sign-offs
      </Link>
    </div>
  )
}
