import { useNavigate, useSearch } from "@tanstack/react-router"
import { useDeliveries } from "@/api/deliveries"
import { useProjects } from "@/api/queries"
import type { components } from "@/api/schema"
import { TableCell, TableRow } from "@/components/ui/table"
import { AppLink } from "@/components/view/app-link"
import { StateChip } from "@/components/view/chip"
import { FilterSelect } from "@/components/view/filters"
import { Empty, Page, QueryPart } from "@/components/view/page"
import { ScrollTable } from "@/components/view/scroll-table"
import { Time } from "@/components/view/time"
import { shortProjectName } from "@/lib/words"

type Delivery = components["schemas"]["Delivery"]

function capitalise(word: string) {
  return word.charAt(0).toUpperCase() + word.slice(1)
}

/** Every project's deliverables: what was reported about each, where it is, and what it waits for */
export function Deliveries() {
  const search: { project?: string; state?: string } = useSearch({ from: "/deliveries" })
  const project = search.project || undefined
  const state = search.state || undefined
  const list = useDeliveries({ project, state })
  const projects = useProjects()
  const navigate = useNavigate()
  const set = (patch: Record<string, string | undefined>) =>
    void navigate({ to: ".", search: { ...search, ...patch } as never, replace: true, resetScroll: false })

  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Page
        title="Deliveries"
        meta="Every project's deliverables. The state is what was last reported about the output, by a system or by a person; one nobody has reported on is only declared."
      >
        <QueryPart query={list} noun="the deliverables">
          {({ deliveries, states }) => (
            <div className="flex min-w-0 flex-col gap-5">
              <div className="flex flex-wrap items-center gap-2.5">
                <FilterSelect
                  label="Project"
                  all="All projects"
                  options={(projects.data ?? []).map((p) => ({ value: p.id ?? "", label: p.name || (p.id ?? "") }))}
                  value={project}
                  onChange={(value) => set({ project: value })}
                />
                <FilterSelect
                  label="State"
                  all="Any state"
                  options={states.map((value) => ({ value, label: capitalise(value) }))}
                  value={state}
                  onChange={(value) => set({ state: value })}
                />
                <p role="status" className="ml-auto text-text-primary/75">
                  {deliveries.length === 1 ? "1 deliverable" : `${deliveries.length} deliverables`}
                </p>
              </div>
              {deliveries.length > 0 ? (
                <ScrollTable label="Deliverables" columns={["Deliverable", "State", "Where", "Review"]}>
                  {deliveries.map((delivery) => (
                    <DeliveryRow key={delivery.id} delivery={delivery} />
                  ))}
                </ScrollTable>
              ) : (
                <Empty>{project || state ? "No deliverables match." : "No project has declared a deliverable yet."}</Empty>
              )}
            </div>
          )}
        </QueryPart>
      </Page>
    </div>
  )
}

const CELL = "whitespace-normal py-3 align-top"
const DETAIL = "text-text-primary/75"

function DeliveryRow({ delivery }: { delivery: Delivery }) {
  const page = `/projects/${delivery.project}/deliverables#${delivery.id}`
  const review = delivery.review
  return (
    <TableRow>
      <TableCell className={`${CELL} min-w-44`}>
        <AppLink href={page} className="font-medium wrap-anywhere">
          {delivery.name}
        </AppLink>
        <p className={DETAIL}>
          {delivery.id} ·{" "}
          <AppLink href={`/projects/${delivery.project}`} title={delivery.project} className="wrap-anywhere">
            {shortProjectName(delivery.project_name) || delivery.project}
          </AppLink>
        </p>
        {delivery.milestone_title ? <p className={`${DETAIL} wrap-anywhere`}>For {delivery.milestone_title}</p> : null}
      </TableCell>
      <TableCell className={`${CELL} min-w-36`}>
        <StateChip state={delivery.reported_state || "declared"} />
        <p className={DETAIL}>{delivery.reported_at ? <Time value={delivery.reported_at} /> : "Waiting for a first report"}</p>
        {delivery.reported_provenance === "user_reported" ? <p className={DETAIL}>User-reported</p> : null}
      </TableCell>
      <TableCell className={`${CELL} min-w-60`}>
        <Where delivery={delivery} />
      </TableCell>
      <TableCell className={`${CELL} min-w-44`}>
        <p>{review?.label}</p>
        {review?.total ? (
          <p className={DETAIL}>
            {review.approved} of {review.total} approved
          </p>
        ) : null}
        {review?.waiting_for?.length ? <p className={`${DETAIL} wrap-anywhere`}>Waiting for {review.waiting_for.join(", ")}</p> : null}
      </TableCell>
    </TableRow>
  )
}

/** The address of the newest report, or the one the deliverable was declared with, and what it is checked by */
function Where({ delivery }: { delivery: Delivery }) {
  const url = delivery.reported_url || delivery.url
  return (
    <>
      {url ? (
        <AppLink href={url} rel="noreferrer" className="wrap-anywhere">
          {url}
        </AppLink>
      ) : null}
      {delivery.reported_version ? <p className={DETAIL}>Version {delivery.reported_version}</p> : null}
      {delivery.artifact && delivery.artifact !== url ? <p className={`${DETAIL} font-mono text-xs wrap-anywhere`}>{delivery.artifact}</p> : null}
      {delivery.label ? <p className={`${DETAIL} font-mono text-xs wrap-anywhere`}>{delivery.label}</p> : null}
      {url || delivery.artifact || delivery.label ? null : <span className={DETAIL}>No address</span>}
    </>
  )
}
