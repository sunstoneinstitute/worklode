import { type ProjectCockpit, useProjectCockpit } from "@/api/projectcockpit"
import { LoadError } from "@/components/ui/load-state"
import { AppLink, RefLink } from "@/components/view/app-link"
import { FactCard } from "@/components/view/fact-card"
import { Time, hasTime } from "@/components/view/time"

type Rally = NonNullable<ProjectCockpit["rally"]>
type Focus = NonNullable<ProjectCockpit["pinned_focus"]>

// Open tasks a rally shows at once; the rest open below them
const SHOWN = 5

/**
 * Where the project is heading: its active rally and its pinned focus
 * (WL-REQ-336), each only when there is one. This is the first of the page's
 * parts that read the cockpit, so it reports a failed load for all of them.
 */
export function ProjectDirection({ projectId }: { projectId: string }) {
  const { data, isError, refetch } = useProjectCockpit(projectId)
  if (!data) {
    return isError ? (
      <LoadError message="Couldn't load the rally, focus, agents and next decision." onRetry={() => void refetch()} />
    ) : null
  }
  if (!data.rally && !data.pinned_focus) return null
  return (
    <div className="flex min-w-0 flex-col gap-4 max-lg:pt-5">
      {data.rally ? <RallyCard rally={data.rally} /> : null}
      {data.pinned_focus ? <FocusCard focus={data.pinned_focus} /> : null}
    </div>
  )
}

function RallyCard({ rally }: { rally: Rally }) {
  const open = rally.open ?? []
  const done = `${rally.done ?? 0} of ${rally.total ?? 0} ${rally.total === 1 ? "task" : "tasks"} done`
  return (
    <FactCard title="Rally" aside={<p>{done}</p>}>
      <p className="text-lg leading-snug font-medium wrap-anywhere">
        <AppLink href={rally.url ?? ""}>{rally.title}</AppLink>
      </p>
      {open.length === 0 ? (
        <p className="text-text-primary/75">{rally.total ? "Every task in it is done." : "It has no tasks yet."}</p>
      ) : (
        <>
          <Members label="Still to finish in the rally" members={open.slice(0, SHOWN)} />
          {open.length > SHOWN ? (
            <details>
              <summary className="cursor-pointer rounded-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/50">
                {open.length - SHOWN} more to finish
              </summary>
              <div className="pt-2">
                <Members label="More to finish in the rally" members={open.slice(SHOWN)} />
              </div>
            </details>
          ) : null}
        </>
      )}
    </FactCard>
  )
}

function Members({ label, members }: { label: string; members: NonNullable<Rally["open"]> }) {
  return (
    <ul aria-label={label} className="flex min-w-0 flex-col gap-2">
      {members.map((task) => (
        <li key={task.id} className="flex min-w-0 gap-3">
          <RefLink refId={task.id ?? ""} href={task.url} />
          <span className="min-w-0 wrap-anywhere">{task.title}</span>
        </li>
      ))}
    </ul>
  )
}

function FocusCard({ focus }: { focus: Focus }) {
  return (
    <FactCard title="Focus">
      <p className="text-lg leading-snug wrap-anywhere whitespace-pre-line">{focus.note}</p>
      <p className="text-text-primary/75">
        Pinned{focus.pinned_by?.name ? ` by ${focus.pinned_by.name}` : ""}
        {hasTime(focus.pinned_at) ? (
          <>
            {" · "}
            <Time value={focus.pinned_at} />
          </>
        ) : null}
      </p>
    </FactCard>
  )
}
