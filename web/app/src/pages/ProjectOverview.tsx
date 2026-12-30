import { useParams } from "@tanstack/react-router"
import { useProject } from "@/api/queries"
import { ProjectSummary } from "@/components/ProjectSummary"
import { TaskList } from "@/components/TaskList"
import { ProjectPath, ProjectStages } from "@/components/investigation/ProjectPath"
import { isInvestigation } from "@/lib/signoffs"
import { cn } from "cn"

/**
 * A project's Overview (WL-REQ-1804): the summary card over the task list.
 * An investigation starts with its path to publication, and the card stands
 * beside it on desktop. On any other project the design's upcoming-meetings
 * sidebar is not rendered (no meetings API); its column stays empty.
 */
export function ProjectOverview() {
  const { projectId } = useParams({ from: "/projects/$projectId/" })
  const investigation = isInvestigation(useProject(projectId).data)
  const wide = investigation ? "lg:col-span-12" : "lg:col-span-8"

  return (
    <main className="flex min-w-0 flex-1 flex-col gap-8 px-5 pb-5 lg:grid lg:grid-cols-12 lg:content-start lg:p-page">
      {investigation ? (
        <>
          <div className="min-w-0 text-sm text-text-primary max-lg:pt-5 lg:col-span-12">
            <ProjectStages projectId={projectId} />
          </div>
          <div className="min-w-0 lg:col-span-8">
            <ProjectPath projectId={projectId} />
          </div>
        </>
      ) : null}
      <div className={cn("min-w-0", investigation ? "lg:col-span-4" : wide)}>
        <ProjectSummary projectId={projectId} />
      </div>
      <div className={cn("min-w-0", wide)}>
        <TaskList projectId={projectId} />
      </div>
    </main>
  )
}
