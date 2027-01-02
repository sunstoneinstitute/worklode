import { type FormEvent, useId, useState } from "react"
import { useParams } from "@tanstack/react-router"
import { toast } from "sonner"
import { type Milestone, useAddReference, useMilestones } from "@/api/planning"
import { HttpError, useProject } from "@/api/queries"
import type { components } from "@/api/schema"
import { usePlanLock } from "@/api/stage"
import { DeliverableRow, DeliverableState } from "@/components/DeliverableRow"
import { PlanNote } from "@/components/investigation/PlanNote"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { RefLink } from "@/components/view/app-link"
import { StateChip } from "@/components/view/chip"
import { People } from "@/components/view/names"
import { Empty, Page, QueryPart, Section } from "@/components/view/page"
import { RowList } from "@/components/view/row-list"
import { Why } from "@/components/view/why"
import { useHashTarget } from "@/hooks/use-hash-target"
import { useSend } from "@/hooks/use-send"
import { shortProjectName } from "@/lib/words"

/**
 * A project's milestones in order, each with the tasks and deliverables its
 * progress counts and the deliverables it depends on (WL-REQ-120, WL-REQ-122).
 * Progress is two counts, never a percentage: they are too small to carry one.
 */
export function ProjectMilestones() {
  const { projectId } = useParams({ from: "/projects/$projectId/milestones" })
  const project = useProject(projectId)
  const milestones = useMilestones(projectId, { children: true })
  const { locked } = usePlanLock(projectId)
  const target = useHashTarget(milestones.isSuccess)

  return (
    <Page title="Milestones" tabTitle={project.data ? `${shortProjectName(project.data.name)}: Milestones` : undefined}>
      <PlanNote projectId={projectId} />
      <QueryPart query={milestones} noun="the milestones">
        {({ milestones: rows, reportStates }) =>
          rows.length === 0 ? (
            <Empty>
              No milestones yet. A milestone is an ordered container in this project, holding the work and the deliverables that belong to one step of it.
            </Empty>
          ) : (
            rows.map((m) => <MilestoneSection key={m.id} milestone={m} states={reportStates} target={target} readOnly={locked} />)
          )
        }
      </QueryPart>
    </Page>
  )
}

function MilestoneSection({ milestone: m, states, target, readOnly }: { milestone: Milestone; states: string[]; target: string; readOnly: boolean }) {
  const { tasks_closed = 0, tasks_total = 0, deliverables_live = 0, deliverables_total = 0 } = m.progress ?? {}
  const tasks = m.children?.tasks ?? []
  const deliverables = m.children?.deliverables ?? []
  return (
    <Section title={m.title || (m.id ?? "")} id={m.id} className="scroll-mt-32">
      <p className="text-text-primary/75">
        <span className="font-mono text-xs">{m.id}</span> · {tasks_closed} of {tasks_total} {tasks_total === 1 ? "task" : "tasks"} closed · {deliverables_live} of{" "}
        {deliverables_total} {deliverables_total === 1 ? "deliverable" : "deliverables"} live
      </p>
      {tasks.length + deliverables.length === 0 ? <Empty>Nothing is attached to this milestone yet.</Empty> : null}
      {tasks.length > 0 ? <TaskTable label={`${m.title} tasks`} tasks={tasks} /> : null}
      {deliverables.length > 0 ? (
        <RowList label={`${m.title} deliverables`}>
          {deliverables.map((d) => (
            <DeliverableRow key={d.id} deliverable={d} states={states} marked={d.id === target} readOnly={readOnly} />
          ))}
        </RowList>
      ) : null}
      <References milestone={m} readOnly={readOnly} />
    </Section>
  )
}

function TaskTable({ label, tasks }: { label: string; tasks: components["schemas"]["Task"][] }) {
  return (
    <div className="rounded-card bg-surface px-3 py-2">
      <Table aria-label={label}>
        <TableHeader>
          <TableRow>
            <TableHead>Task</TableHead>
            <TableHead>Title</TableHead>
            <TableHead>State</TableHead>
            <TableHead>Assignee</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {tasks.map((t) => (
            <TableRow key={t.id}>
              <TableCell>
                <RefLink refId={t.id ?? ""} href={`/tasks/${t.id}`} />
              </TableCell>
              <TableCell className="min-w-40 whitespace-normal wrap-anywhere">{t.title}</TableCell>
              <TableCell>
                <StateChip state={t.state ?? ""} />
              </TableCell>
              <TableCell>{t.assignee ? <People ids={[t.assignee]} /> : <span className="text-text-primary/75">unassigned</span>}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

/** The deliverables this milestone depends on, which may be another project's, and a form to add one */
function References({ milestone: m, readOnly }: { milestone: Milestone; readOnly: boolean }) {
  const rows = m.children?.references ?? []
  return (
    <div className="flex flex-col gap-3 pt-2">
      <h3 className="text-base font-medium">Depends on</h3>
      {rows.length === 0 ? (
        <Empty>This milestone depends on no deliverable.</Empty>
      ) : (
        <div className="rounded-card bg-surface px-3 py-2">
          <Table aria-label={`Deliverables ${m.title} depends on`}>
            <TableHeader>
              <TableRow>
                <TableHead>Deliverable</TableHead>
                <TableHead>Name</TableHead>
                <TableHead>State</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((d) => (
                <TableRow key={d.id}>
                  <TableCell>
                    <RefLink refId={d.id ?? ""} href={`/projects/${d.project}/deliverables#${d.id}`} />
                  </TableCell>
                  <TableCell className="min-w-40 whitespace-normal wrap-anywhere">{d.name}</TableCell>
                  <TableCell>
                    <DeliverableState state={d.reported_state} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {readOnly ? null : <AddReference milestone={m} />}
    </div>
  )
}

/**
 * The deliverable is typed, not picked: a menu would have to list every
 * project's deliverables to be of use.
 */
function AddReference({ milestone: m }: { milestone: Milestone }) {
  const id = useId()
  const [deliverable, setDeliverable] = useState("")
  const add = useAddReference()
  const { sending, send } = useSend()
  const refusal = add.error ? (add.error instanceof HttpError && add.error.fields?.to) || <Why error={add.error} /> : null

  async function submit(event: FormEvent) {
    event.preventDefault()
    const typed = deliverable.trim()
    if (!(await send(() => add.mutateAsync({ milestone: m.id ?? "", deliverable: typed })))) return
    setDeliverable("")
    toast.success(`${m.title || m.id} now depends on ${typed}`)
  }

  return (
    <form onSubmit={(event) => void submit(event)} noValidate aria-busy={sending} className="flex max-w-md flex-col items-start gap-3">
      <Field data-invalid={refusal ? true : undefined}>
        <FieldLabel htmlFor={id}>Add a deliverable it depends on</FieldLabel>
        <Input
          id={id}
          value={deliverable}
          readOnly={sending}
          onChange={(event) => {
            setDeliverable(event.target.value)
            if (add.isError) add.reset()
          }}
          maxLength={200}
          autoComplete="off"
          aria-required
          aria-invalid={refusal ? true : undefined}
          aria-describedby={refusal ? `${id}-hint ${id}-error` : `${id}-hint`}
        />
        <FieldDescription id={`${id}-hint`}>Its id, from this project or another, such as COW-DEL-3. The Deliverables page shows it under the name.</FieldDescription>
        {refusal ? <FieldError id={`${id}-error`}>{refusal}</FieldError> : null}
      </Field>
      <Button type="submit" variant="outline" disabled={sending}>
        {sending ? "Adding…" : "Add"}
      </Button>
    </form>
  )
}
