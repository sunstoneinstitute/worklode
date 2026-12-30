import type { QueryClient } from "@tanstack/react-query"
import {
  type ErrorComponentProps,
  type RouterHistory,
  createRootRouteWithContext,
  createRoute,
  createRouter,
  useRouter,
} from "@tanstack/react-router"
import { LoginRedirect, meQueryOptions } from "@/api/queries"
import { coerceSearch } from "@/components/ui/data-table/url-state"
import { LoadError } from "@/components/ui/load-state"
import { Main } from "@/components/view/main"
import { ProjectLayout } from "@/layouts/ProjectLayout"
import { RootLayout } from "@/layouts/RootLayout"
import { isDocumentTab } from "@/lib/content-types"
import { parseSearch, stringifySearch } from "@/lib/search-params"
import { Approval } from "@/pages/Approval"
import { Deliveries } from "@/pages/Deliveries"
import { Documents } from "@/pages/Documents"
import { Drift } from "@/pages/Drift"
import { TASK_PATHS } from "@/lib/task-kinds"
import { Document, DocumentById } from "@/pages/Document"
import { DocumentVersion, DocumentVersionById } from "@/pages/DocumentVersion"
import { EditBody } from "@/pages/EditBody"
import { EditIdea } from "@/pages/EditIdea"
import { EditRule } from "@/pages/EditRule"
import { Home } from "@/pages/Home"
import { IdeaIntake } from "@/pages/IdeaIntake"
import { Ideas } from "@/pages/Ideas"
import { Inbox } from "@/pages/Inbox"
import { Intake } from "@/pages/Intake"
import { NewDeliverable } from "@/pages/NewDeliverable"
import { NewIdea } from "@/pages/NewIdea"
import { NotFound } from "@/pages/NotFound"
import { ProjectActivity } from "@/pages/ProjectActivity"
import { ProjectCosts } from "@/pages/ProjectCosts"
import { ProjectCrew } from "@/pages/ProjectCrew"
import { ProjectDecisions } from "@/pages/ProjectDecisions"
import { ProjectDeleted } from "@/pages/ProjectDeleted"
import { ProjectDeliverables } from "@/pages/ProjectDeliverables"
import { ProjectDocuments } from "@/pages/ProjectDocuments"
import { ProjectMilestones } from "@/pages/ProjectMilestones"
import { ProjectOverview } from "@/pages/ProjectOverview"
import { ProjectProgress } from "@/pages/ProjectProgress"
import { ProjectReviews } from "@/pages/ProjectReviews"
import { ProjectTasks } from "@/pages/ProjectTasks"
import { Review } from "@/pages/Review"
import { Reviews } from "@/pages/Reviews"
import { Rule } from "@/pages/Rule"
import { Projects } from "@/pages/Projects"
import { Task, TaskById } from "@/pages/Task"
import { Tasks } from "@/pages/Tasks"
import { Term } from "@/pages/Term"

// Shown instead of TanStack Router's default "Something went wrong!" page
// when the root loader (fetching whoami, below) fails. Retrying re-runs
// every active route's loader. Blank while a login redirect is under way.
function RootError({ error }: ErrorComponentProps) {
  const router = useRouter()
  if (error instanceof LoginRedirect) return null
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Main className="p-5 lg:p-page">
        <LoadError message="Couldn't load the app." onRetry={() => router.invalidate()} />
      </Main>
    </div>
  )
}

const rootRoute = createRootRouteWithContext<{ queryClient: QueryClient }>()({
  component: RootLayout,
  notFoundComponent: NotFound,
  errorComponent: RootError,
  // The header needs the signed-in actor on every page
  loader: ({ context }) => context.queryClient.ensureQueryData(meQueryOptions),
})

const homeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/",
  component: Home,
})

const inboxRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "inbox",
  component: Inbox,
})

const projectsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "projects",
  component: Projects,
  validateSearch: coerceSearch,
})

const tasksRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "tasks",
  component: Tasks,
  validateSearch: coerceSearch,
})

const taskByIdRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "tasks/$taskId",
  component: TaskById,
})

const ideasRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "ideas",
  component: Ideas,
  validateSearch: coerceSearch,
})

const newIdeaRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "ideas/new",
  component: NewIdea,
})

const editIdeaRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "ideas/$ideaId/edit",
  component: EditIdea,
})

const ideaIntakeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "ideas/$ideaId/intake",
  component: IdeaIntake,
})

const intakeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "intake",
  component: Intake,
})

const documentsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "docs",
  component: Documents,
  validateSearch: coerceSearch,
})

const deliveriesRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "deliveries",
  component: Deliveries,
  validateSearch: coerceSearch,
})

const driftRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "drift",
  component: Drift,
})

const reviewsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "reviews",
  component: Reviews,
})

const approvalRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "approvals/$approvalId",
  component: Approval,
})

// Pages under a project hang off this route as they are ported
const projectRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "projects/$projectId",
  component: ProjectLayout,
})

const projectOverviewRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "/",
  component: ProjectOverview,
})

const projectCrewRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "crew",
  component: ProjectCrew,
})

const projectDeletedRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "deleted",
  component: ProjectDeleted,
})

const projectActivityRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "activity",
  component: ProjectActivity,
  validateSearch: coerceSearch,
})

const projectDeliverablesRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "deliverables",
  component: ProjectDeliverables,
})

const newDeliverableRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "deliverables/new",
  component: NewDeliverable,
})

const projectMilestonesRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "milestones",
  component: ProjectMilestones,
})

const isoDay = (value: unknown) =>
  typeof value === "string" && /^\d{4}-\d{2}-\d{2}$/.test(value) ? value : undefined

const projectCostsRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "costs",
  component: ProjectCosts,
  validateSearch: (raw: Record<string, unknown>): { from?: string; split?: string } => ({
    from: isoDay(raw.from),
    split: isoDay(raw.split),
  }),
})

const projectDocumentsRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "documents",
  component: ProjectDocuments,
  // The Files & links table keeps its sort and filters beside the tab
  validateSearch: (raw: Record<string, unknown>) => {
    const search = coerceSearch(raw)
    return { ...search, tab: isDocumentTab(search.tab) ? search.tab : "specs" }
  },
})

const projectProgressRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "progress",
  component: ProjectProgress,
  // Specs are the default, and have no search
  validateSearch: (raw: Record<string, unknown>): { by?: "userstory" } => (raw.by === "userstory" ? { by: "userstory" } : {}),
})

const projectTasksRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "tasks",
  component: ProjectTasks,
  validateSearch: coerceSearch,
})

// A rule's page, and one of its versions, on the canonical URLs (WL-REQ-1756)
const ruleRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "rule/$n",
  component: Rule,
})

const ruleVersionRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "rule/$n/$ver",
  component: Rule,
})

// A definition's page, by the slug of the term it defines (WL-REQ-1368)
const termRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "term/$slug",
  component: Term,
})
// A task's page, under its kind (WL-REQ-1755). One route for each kind, so an
// address of no kind stays the server's to answer.
const taskPageRoutes = TASK_PATHS.map((kind) =>
  createRoute({
    getParentRoute: () => projectRoute,
    path: `${kind}/$n`,
    component: Task,
  }),
)

// ?body= names the text a document's page shows: `source` the stored text,
// `text` the readable one where the page would open on changes
const documentSearch = (raw: Record<string, unknown>): { body?: "source" | "text" } => (raw.body === "source" || raw.body === "text" ? { body: raw.body } : {})

// ?from= names the version to compare a version with
const documentVersionSearch = (raw: Record<string, unknown>): { from?: number } => {
  const from = Number(raw.from)
  return Number.isInteger(from) && from > 0 ? { from } : {}
}

// A document's page, its versions and its editor, on the canonical URLs
// (WL-REQ-1757). The literal kinds win over $kind, so a kind with a version
// page needs its own edit route.
const documentRoutes = (["spec", "plan"] as const).flatMap((kind) => [
  createRoute({ getParentRoute: () => projectRoute, path: `${kind}/$n`, component: () => <Document kind={kind} />, validateSearch: documentSearch }),
  createRoute({ getParentRoute: () => projectRoute, path: `${kind}/$n/$ver`, component: () => <DocumentVersion kind={kind} />, validateSearch: documentVersionSearch }),
  createRoute({ getParentRoute: () => projectRoute, path: `${kind}/$n/edit`, component: () => <EditBody kind={kind} /> }),
])

// A document with no address under a project: a deleted one, or one that
// never got a number
const documentByIdRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "docs/$id",
  component: DocumentById,
  validateSearch: documentSearch,
})

const documentVersionByIdRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "docs/versions/$id/$n",
  component: DocumentVersionById,
  validateSearch: documentVersionSearch,
})

// The body editors, on the canonical URLs (WL-RULE-1306). The literal "rule"
// wins over $kind, as it does on the server.
const editBodyRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "$kind/$n/edit",
  component: EditBody,
})

const editRuleRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "rule/$n/edit",
  component: EditRule,
})

const projectDecisionsRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "decisions",
  component: ProjectDecisions,
})

const projectReviewsRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "reviews",
  component: ProjectReviews,
})

const reviewRoute = createRoute({
  getParentRoute: () => projectRoute,
  path: "reviews/$reviewId",
  component: Review,
})

export const routeTree = rootRoute.addChildren([
  homeRoute,
  inboxRoute,
  projectsRoute,
  tasksRoute,
  taskByIdRoute,
  ideasRoute,
  newIdeaRoute,
  editIdeaRoute,
  ideaIntakeRoute,
  intakeRoute,
  deliveriesRoute,
  documentsRoute,
  driftRoute,
  reviewsRoute,
  approvalRoute,
  documentByIdRoute,
  documentVersionByIdRoute,
  projectRoute.addChildren([
    projectOverviewRoute,
    projectActivityRoute,
    projectCostsRoute,
    projectCrewRoute,
    projectDeletedRoute,
    projectDeliverablesRoute,
    newDeliverableRoute,
    projectMilestonesRoute,
    projectDocumentsRoute,
    projectProgressRoute,
    projectTasksRoute,
    ruleRoute,
    ruleVersionRoute,
    termRoute,
    ...taskPageRoutes,
    ...documentRoutes,
    editBodyRoute,
    editRuleRoute,
    projectDecisionsRoute,
    projectReviewsRoute,
    reviewRoute,
  ]),
])

/**
 * The app's router. Browser history by default; tests pass a memory
 * history. Loaders get the query client through the router context.
 */
export function createAppRouter({
  history,
  queryClient,
}: {
  history?: RouterHistory
  queryClient: QueryClient
}) {
  return createRouter({ routeTree, history, context: { queryClient }, scrollRestoration: true, parseSearch, stringifySearch })
}

// Makes every Link, useNavigate and useParams type-check against these routes
declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof createAppRouter>
  }
}
