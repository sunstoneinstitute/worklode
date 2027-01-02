import { type FormEvent, type ReactNode, useCallback, useMemo, useState } from "react"
import { Link } from "@tanstack/react-router"
import { useCreateTask, useDeleteTask, useUpdateTask } from "@/api/mutations"
import { useProjectCockpit, workItems } from "@/api/projectcockpit"
import { useCrew, useProjects, useTasks } from "@/api/queries"
import { useProjectClosed } from "@/api/stage"
import type { Project, Task } from "@/api/types"
import { TrashIcon } from "@/components/icons"
import { Button } from "@/components/ui/button"
import { DataTable, type DataTableColumn, type DataTableUser, ReadOnlyBadge, formatIsoDate, userHandle } from "@/components/ui/data-table"
import { Input } from "@/components/ui/input"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { EvidenceChip, evidenceLabel } from "@/components/view/chip"
import { useSend } from "@/hooks/use-send"
import { useTableUrlState } from "@/hooks/use-table-url-state"
import { shortProjectName } from "@/lib/words"

// Worklode's task states. The server decides which a task can move to and
// refuses the rest (WL-REQ-1803).
const STATE_OPTIONS = [
  { value: "draft", label: "Draft" },
  { value: "ready", label: "Ready" },
  { value: "in_progress", label: "In progress", colorVar: "--color-accent" },
  { value: "in_review", label: "In review", colorVar: "--color-accent" },
  { value: "merged", label: "Merged", colorVar: "--color-highlight" },
  { value: "completed", label: "Completed", colorVar: "--color-highlight" },
  { value: "deployed_dev", label: "Deployed dev", colorVar: "--color-highlight" },
  { value: "deployed_prod", label: "Deployed prod", colorVar: "--color-highlight" },
  { value: "released", label: "Released", colorVar: "--color-highlight" },
  { value: "abandoned", label: "Abandoned" },
]

// What a task list fetches until its State filter names others: the closed
// states make up most tasks and most of the response (WL-REQ-1803).
const OPEN_STATES = ["draft", "ready", "in_progress", "in_review"]

// A closed project keeps its tasks to read, and most of them are done
const ALL_STATES = STATE_OPTIONS.map((o) => o.value)

const PRIORITY_OPTIONS = [
  { value: "critical", label: "Critical", colorVar: "--color-accent-warn" },
  { value: "high", label: "High", colorVar: "--color-accent-warn" },
  { value: "medium", label: "Medium", colorVar: "--color-accent" },
  { value: "low", label: "Low" },
]

/** The task's page by its id, which moves to its canonical URL (WL-RULE-1306) */
function TaskPageLink({ task, children }: { task: Task; children: ReactNode }) {
  return (
    <Link to="/tasks/$taskId" params={{ taskId: task.id ?? "" }} className="underline-offset-2 transition-colors hover:text-highlight hover:underline">
      {children}
    </Link>
  )
}

// key is the Task field ("id"), so sort and the text filter act on the ref
const REF_COLUMN: DataTableColumn<Task> = {
  key: "id",
  label: "Ref",
  type: "text",
  width: "w-30",
  render: (task) => <TaskPageLink task={task}>{task.id}</TaskPageLink>,
}

const TITLE_COLUMN: DataTableColumn<Task> = {
  key: "title",
  label: "Title",
  type: "text",
  width: "w-70",
  filterable: false,
  render: (task) => <TaskPageLink task={task}>{task.title}</TaskPageLink>,
}

// Only on /tasks, where tasks from every project mix
function projectColumn(projects: Project[] | undefined): DataTableColumn<Task> {
  return {
    key: "project",
    label: "Project",
    type: "select",
    width: "w-45",
    options: (projects ?? []).map((project) => ({ value: project.id ?? "", label: shortProjectName(project.name) })),
    // Only once projects have loaded: until then every project is unknown
    unknownLabel: projects ? "Deleted project" : undefined,
  }
}

/** A task with the evidence for its state, which the project's cockpit serves */
type EvidencedTask = Task & { evidence?: string; evidenceSummary?: string }

// Only on a project's Overview: how each state is known (WL-REQ-329, WL-REQ-336)
const EVIDENCE_COLUMN: DataTableColumn<Task> = {
  key: "evidence",
  label: "Evidence",
  type: "select",
  width: "w-40",
  options: ["declared", "user_reported", "observed"].map((value) => ({ value, label: evidenceLabel(value) })),
  render: ({ evidence, evidenceSummary }: EvidencedTask) =>
    evidence ? <EvidenceChip category={evidence} summary={evidenceSummary} /> : null,
}

const OTHER_COLUMNS: DataTableColumn<Task>[] = [
  { key: "assignee", label: "Assignee", type: "user", width: "w-50" },
  { key: "due", label: "Due", type: "date", width: "w-40" },
  { key: "state", label: "State", type: "select", width: "w-40", options: STATE_OPTIONS },
  { key: "priority", label: "Priority", type: "select", width: "w-35", options: PRIORITY_OPTIONS },
  {
    key: "actions",
    label: "",
    type: "actions",
    actions: [
      {
        id: "delete",
        label: "Delete task",
        icon: <TrashIcon size={20} />,
        variant: "destructive",
        confirm: (task) => `Delete ${task.id}?`,
        onSelect: (_task, { removeRow }) => removeRow(),
      },
    ],
  },
]

// Module-level so DataTable gets a stable array and function; new ones each
// render would rebuild every column
const COLUMNS = [REF_COLUMN, TITLE_COLUMN, ...OTHER_COLUMNS]
const EVIDENCED_COLUMNS = COLUMNS.flatMap((column) => (column.key === "state" ? [column, EVIDENCE_COLUMN] : [column]))

/** The same columns without a way to change anything, for a closed project */
function closedColumns(users: DataTableUser[]): DataTableColumn<Task>[] {
  const assignee = (task: Task) => {
    const user = users.find((u) => u.id === task.assignee)
    return user ? userHandle(user) : task.assignee || "Unassigned"
  }
  const badge = (key: "state" | "priority", options: typeof STATE_OPTIONS) => (task: Task) => <ReadOnlyBadge value={task[key] ?? ""} options={options} />
  const cells: Record<string, (task: Task) => ReactNode> = {
    assignee,
    due: (task) => formatIsoDate(task.due ?? ""),
    state: badge("state", STATE_OPTIONS),
    priority: badge("priority", PRIORITY_OPTIONS),
  }
  return COLUMNS.filter((c) => c.type !== "actions").map((c) => ({ ...c, render: c.render ?? cells[c.key] }))
}

function getTaskId(task: Task) {
  return task.id ?? ""
}

/**
 * The task table (WL-REQ-1803). `projectId` shows only that project's
 * tasks and new tasks join it. `showProject` adds the Project column and a
 * project picker to the new-task form, for /tasks. `syncWithUrl` keeps
 * sort, filters and search in the URL. `showEvidence` adds how each state
 * is known, for a project's Overview. In a closed project the tasks are
 * there to read only.
 */
export function TaskList({
  projectId,
  showProject = false,
  showEvidence = false,
  syncWithUrl = false,
}: {
  projectId?: string
  showProject?: boolean
  showEvidence?: boolean
  syncWithUrl?: boolean
}) {
  const crew = useCrew()
  const projects = useProjects()
  const createTask = useCreateTask()
  const updateTask = useUpdateTask()
  const deleteTask = useDeleteTask()
  const closed = useProjectClosed(projectId ?? "")
  const users = useMemo<DataTableUser[]>(
    () => (crew.data ?? []).map((c) => ({ id: c.actor ?? "", name: c.display_name || (c.actor ?? "") })),
    [crew.data],
  )
  // The Project column exists from the first render, so URL filters on it
  // are never dropped as unknown
  const columns = useMemo(
    () =>
      showProject
        ? [REF_COLUMN, TITLE_COLUMN, projectColumn(projects.data), ...OTHER_COLUMNS]
        : closed
          ? closedColumns(users)
          : showEvidence
            ? EVIDENCED_COLUMNS
            : COLUMNS,
    [showProject, showEvidence, projects.data, closed, users],
  )
  const urlState = useTableUrlState(columns, { enabled: syncWithUrl })
  const stateFilter = urlState.viewState?.columnFilters.find((f) => f.id === "state")?.value as string[] | undefined
  const tasks = useTasks({ project: projectId, states: stateFilter?.length ? stateFilter : closed ? ALL_STATES : OPEN_STATES })
  const cockpit = useProjectCockpit(projectId ?? "", { enabled: showEvidence }).data
  const rows = useMemo<EvidencedTask[] | undefined>(() => {
    if (!cockpit) return tasks.data
    const evidence = new Map(workItems(cockpit).map((item) => [item.id, item.status_evidence]))
    return tasks.data?.map((task) => {
      const { category, summary } = evidence.get(task.id) ?? {}
      return { ...task, evidence: category, evidenceSummary: summary }
    })
  }, [tasks.data, cockpit])

  const updateMutate = updateTask.mutate
  const deleteMutate = deleteTask.mutate
  const onUpdateRow = useCallback((id: string, patch: Partial<Task>) => updateMutate({ id, patch }), [updateMutate])
  const onRemoveRow = useCallback((id: string) => deleteMutate(id), [deleteMutate])

  if (!tasks.data) {
    if (tasks.isError) return <LoadError message="Couldn't load tasks." onRetry={() => void tasks.refetch()} />
    return <LoadingBlock label="Loading tasks" className="h-80" />
  }

  return (
    <DataTable
      stackOnPhones
      columns={columns}
      data={rows ?? tasks.data}
      getRowId={getTaskId}
      users={users}
      onUpdateRow={onUpdateRow}
      onRemoveRow={onRemoveRow}
      title="Tasks"
      titleAs={syncWithUrl ? "h1" : "h2"}
      // Not while the rows are those of the filter before
      empty={(filtered) => (tasks.isPlaceholderData ? undefined : filtered ? "No tasks match." : closed ? "This project had no tasks." : "No open tasks. Filter by state to see the finished ones.")}
      {...urlState}
      toolbarActions={
        closed ? null : (
          <NewTask
            projects={showProject ? (projects.data ?? []) : undefined}
            onAdd={(title, project) => createTask.mutateAsync({ title, project: projectId ?? project, kind: "feature", priority: "medium" })}
          />
        )
      }
    />
  )
}

function NewTask({
  projects,
  onAdd,
}: {
  /** Offered as a picker when set (on /tasks); otherwise the list's own project is used */
  projects?: Project[]
  onAdd: (title: string, project: string) => Promise<unknown>
}) {
  const [title, setTitle] = useState("")
  const [project, setProject] = useState("")
  const { sending, send } = useSend()

  async function submit(event: FormEvent) {
    event.preventDefault()
    // The title stays until the task exists
    if (await send(() => onAdd(title.trim(), project))) setTitle("")
  }

  return (
    <form onSubmit={(event) => void submit(event)} aria-busy={sending} className="flex flex-wrap items-center gap-2.5 max-md:w-full">
      <Input
        aria-label="New task title"
        placeholder="New task"
        value={title}
        readOnly={sending}
        onChange={(e) => setTitle(e.target.value)}
        className="min-w-0 max-md:flex-1 md:w-56"
      />
      {projects && (
        <Select value={project} onValueChange={setProject}>
          <SelectTrigger aria-label="Project" className="w-44">
            <SelectValue placeholder="Project" />
          </SelectTrigger>
          <SelectContent>
            {projects.map((p) => (
              <SelectItem key={p.id} value={p.id ?? ""}>
                {p.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
      <Button type="submit" size="sm" disabled={!title.trim() || (projects && !project) || sending}>
        Add task
      </Button>
    </form>
  )
}
