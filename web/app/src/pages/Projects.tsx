import { Link } from "@tanstack/react-router"
import { useProjects } from "@/api/queries"
import { DataTable, type DataTableColumn } from "@/components/ui/data-table"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import { AppLink } from "@/components/view/app-link"
import { Main } from "@/components/view/main"
import { usePageTitle } from "@/hooks/use-page-title"
import { useTableUrlState } from "@/hooks/use-table-url-state"

type Row = { id: string; name: string; key: string; horizon: string; repos: string }

// WL-RULE-1445
const HORIZON: Record<string, string> = { bounded: "it has an end", standing: "no planned end" }

const COLUMNS: DataTableColumn<Row>[] = [
  {
    key: "name",
    label: "Name",
    type: "text",
    width: "w-70",
    filterable: false,
    render: (row) => (
      <Link
        to="/projects/$projectId"
        params={{ projectId: row.id }}
        className="underline-offset-2 transition-colors hover:text-highlight hover:underline"
      >
        {row.name}
      </Link>
    ),
  },
  { key: "key", label: "Key", type: "text", width: "w-30", filterable: false },
  { key: "horizon", label: "Horizon", type: "text", width: "w-60", filterable: false, render: (row) => (HORIZON[row.horizon] ? `${row.horizon}, ${HORIZON[row.horizon]}` : row.horizon) },
  { key: "repos", label: "Repositories", type: "text", filterable: false },
]

// Module-level so DataTable gets a stable function; a new one each render
// would rebuild every column
function getRowId(row: Row) {
  return row.id
}

export function Projects() {
  usePageTitle("Projects")
  const projects = useProjects()
  const urlState = useTableUrlState(COLUMNS)

  let content
  if (projects.isPending) content = <LoadingBlock label="Loading projects" className="h-64" />
  else if (!projects.data) content = <LoadError message="Couldn't load projects." onRetry={() => void projects.refetch()} />
  else {
    const rows: Row[] = projects.data.map((project) => ({
      id: project.id ?? "",
      name: project.name ?? "",
      key: project.key ?? "",
      horizon: project.horizon ?? "",
      repos: (project.repos ?? []).map((mapping) => mapping.repo).join(", "),
    }))
    content = (
      // The table copies `data` when it mounts; a new key per fetch shows a refetch
      <DataTable
        key={projects.dataUpdatedAt}
        columns={COLUMNS}
        {...urlState}
        data={rows}
        getRowId={getRowId}
        title="Projects"
        titleAs="h1"
        empty={(filtered) => (filtered ? "No projects match." : "No projects yet.")}
      />
    )
  }

  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Main className="flex flex-col gap-6 p-5 pt-8 lg:p-page">
        {content}
        <p>
          <AppLink href="/deliveries">Every project's deliverables</AppLink>, and what has been reported about them.
        </p>
      </Main>
    </div>
  )
}
