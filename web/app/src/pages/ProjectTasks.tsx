import { useParams } from "@tanstack/react-router"
import { useProject } from "@/api/queries"
import { TaskList } from "@/components/TaskList"
import { Main } from "@/components/view/main"
import { usePageTitle } from "@/hooks/use-page-title"
import { shortProjectName } from "@/lib/words"

/** A project's tasks, under the project layout (WL-REQ-1803) */
export function ProjectTasks() {
  const { projectId } = useParams({ from: "/projects/$projectId/tasks" })
  const project = useProject(projectId)
  usePageTitle(project.data ? `${shortProjectName(project.data.name)}: Tasks` : undefined)
  return (
    <Main className="p-5 pt-8 lg:p-page">
      <TaskList projectId={projectId} syncWithUrl />
    </Main>
  )
}
