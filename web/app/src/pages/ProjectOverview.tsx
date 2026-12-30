import { useParams } from "@tanstack/react-router"
import { useProject } from "@/api/queries"
import { AgentsAtWork } from "@/components/AgentsAtWork"
import { DecisionRail } from "@/components/DecisionRail"
import { ProjectDirection } from "@/components/ProjectDirection"
import { ProjectSummary } from "@/components/ProjectSummary"
import { TaskList } from "@/components/TaskList"
import { Main } from "@/components/view/main"
import { usePageTitle } from "@/hooks/use-page-title"

/**
 * A project's Overview (WL-REQ-1804, WL-REQ-336). The main column says where
 * the project is heading, then what is late and in hand; the side column holds
 * the decisions and exceptions. The stage panel goes first in the main column.
 */
export function ProjectOverview() {
  const { projectId } = useParams({ from: "/projects/$projectId/" })
  const { name } = useProject(projectId).data ?? {}
  usePageTitle(name)

  return (
    <div className="flex flex-col gap-10 px-5 pb-5 lg:grid lg:flex-1 lg:grid-cols-12 lg:items-stretch lg:gap-0 lg:p-0">
      <Main className="flex min-w-0 flex-col gap-8 lg:col-span-8 lg:p-page">
        <h1 className="sr-only">{name}</h1>
        <ProjectDirection projectId={projectId} />
        <ProjectSummary projectId={projectId} />
        <AgentsAtWork projectId={projectId} />
        <TaskList projectId={projectId} showEvidence />
      </Main>
      <DecisionRail projectId={projectId} />
    </div>
  )
}
