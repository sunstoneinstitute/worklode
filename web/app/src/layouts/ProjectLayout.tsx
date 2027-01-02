import { Fragment, type ReactNode } from "react"
import { Outlet, useParams } from "@tanstack/react-router"
import { HttpError, useProject } from "@/api/queries"
import { ProjectToolbar } from "@/components/ProjectToolbar"
import { LoadError } from "@/components/ui/load-state"
import { AppLink } from "@/components/view/app-link"
import { Main } from "@/components/view/main"
import { shortProjectName } from "@/lib/words"
import { NotFound } from "@/pages/NotFound"

/**
 * A project's pages share the project toolbar under the header. The
 * toolbar is sticky, so it must sit directly in this tall wrapper — a
 * wrapper sized to the toolbar alone gives it nowhere to stick (see
 * AGENTS.md). lg:flex-col lets Project Overview's grid stretch to the
 * bottom of the window, as its own wrapper used to. A project id the
 * server doesn't know gets the Not Found page instead; any other failure
 * shows an error with Retry in place of the toolbar and page, since
 * nothing below it can be trusted without the project. Once the project is
 * here a later read that fails changes nothing: the page may hold typed text.
 * The page starts anew for each project, so what was typed in one never
 * stands in another.
 */
export function ProjectLayout() {
  const { projectId } = useParams({ from: "/projects/$projectId" })
  const project = useProject(projectId)

  if (project.isError && !project.data) {
    if (project.error instanceof HttpError && project.error.status === 404) return <NotFound />
    return (
      <div className="min-h-screen bg-background pt-13 lg:pt-19">
        <Main className="p-5 lg:p-page">
          <LoadError message="Couldn't load this project." onRetry={() => void project.refetch()} />
        </Main>
      </div>
    )
  }

  return (
    <ProjectFrame projectId={projectId}>
      <Fragment key={projectId}>
        <Outlet />
      </Fragment>
    </ProjectFrame>
  )
}

/** The project toolbar above a page. `projectId` is undefined until a page outside the project's own addresses knows it. */
export function ProjectFrame({ projectId, children }: { projectId: string | undefined; children: ReactNode }) {
  return (
    <div className="min-h-screen bg-background pt-13 lg:flex lg:flex-col lg:pt-19">
      {projectId ? <Toolbar projectId={projectId} /> : null}
      {children}
    </div>
  )
}

function Toolbar({ projectId }: { projectId: string }) {
  const project = useProject(projectId)
  const name = project.data?.name ?? ""
  return (
    <>
      <ProjectToolbar projectId={projectId} projectName={name} hasSpecs={project.data?.has_specs} />
      {/* The toolbar has no room on a narrow window, so the project's name stands here */}
      <nav aria-label="Breadcrumb" className="px-5 pt-5 text-13 wrap-anywhere text-text-primary lg:hidden">
        <AppLink href="/projects">Projects</AppLink>
        {" / "}
        <AppLink href={`/projects/${encodeURIComponent(projectId)}`}>{shortProjectName(name)}</AppLink>
      </nav>
    </>
  )
}
