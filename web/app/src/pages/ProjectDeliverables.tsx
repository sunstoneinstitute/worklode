import { Link, useParams } from "@tanstack/react-router"
import { type Deliverable, type Milestone, useDeliverables, useMilestones } from "@/api/planning"
import { useProject } from "@/api/queries"
import { DeliverableRow } from "@/components/DeliverableRow"
import { Button } from "@/components/ui/button"
import { Empty, Page, QueryPart, Section } from "@/components/view/page"
import { RowList } from "@/components/view/row-list"
import { useHashTarget } from "@/hooks/use-hash-target"

const UNATTACHED = "No milestone"

/** The deliverables of each milestone that has any, in milestone order, then the rest, so no row is ever dropped */
function groups(deliverables: Deliverable[], milestones: Milestone[]) {
  const known = new Set(milestones.map((m) => m.id))
  return [
    ...milestones.map((m) => ({ id: m.id, title: m.title || (m.id ?? ""), rows: deliverables.filter((d) => d.milestone === m.id) })),
    { id: undefined, title: UNATTACHED, rows: deliverables.filter((d) => !d.milestone || !known.has(d.milestone)) },
  ].filter((group) => group.rows.length > 0)
}

/** What a project ships, by milestone, and what was last reported about each (WL-RULE-121, WL-REQ-120) */
export function ProjectDeliverables() {
  const { projectId } = useParams({ from: "/projects/$projectId/deliverables" })
  const project = useProject(projectId)
  const deliverables = useDeliverables(projectId)
  const milestones = useMilestones(projectId)
  const target = useHashTarget(deliverables.isSuccess && milestones.isSuccess)

  return (
    <Page
      title="Deliverables"
      tabTitle={project.data ? `${project.data.name}: Deliverables` : undefined}
      actions={
        <Button asChild>
          <Link to="/projects/$projectId/deliverables/new" params={{ projectId }}>
            Declare a deliverable
          </Link>
        </Button>
      }
    >
      <QueryPart query={deliverables} noun="the deliverables">
        {({ deliverables: rows, reportStates }) =>
          rows.length === 0 ? (
            <Empty>
              No deliverable is declared for this project yet. A deliverable is what the project ships — a dataset, an analysis, a report, a story — and
              declaring one states the intent, not that it exists.
            </Empty>
          ) : (
            <QueryPart query={milestones} noun="the milestones">
              {(data) => {
                const list = groups(rows, data.milestones)
                return list.map((group) => {
                  const items = (
                    <RowList label={group.id ? `Deliverables of ${group.title}` : list.length > 1 ? `Deliverables with no milestone` : "Deliverables"}>
                      {group.rows.map((d) => (
                        <DeliverableRow key={d.id} deliverable={d} states={reportStates} marked={d.id === target} />
                      ))}
                    </RowList>
                  )
                  // A project that uses no milestones needs no heading that says so
                  if (!group.id && list.length === 1) return <div key="all">{items}</div>
                  return (
                    <Section key={group.id ?? UNATTACHED} title={group.title} count={group.rows.length}>
                      {items}
                    </Section>
                  )
                })
              }}
            </QueryPart>
          )
        }
      </QueryPart>
      <p className="max-w-prose text-text-primary/75">
        A deliverable's state is what was last reported about it. Some reports come by themselves: a data catalogue sends one, or a scheduled check visits the
        deliverable's address. For the rest, people press Report, and the row says User-reported, because nobody has checked it. A deliverable with no report
        yet says declared.
      </p>
    </Page>
  )
}
