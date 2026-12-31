import { Link } from "@tanstack/react-router"
import { usePlanLock } from "@/api/stage"
import { useProjectCrew } from "@/api/queries"
import { linkClass } from "@/components/view/app-link"

/** Why a page offers nothing that changes what the project delivers, in the place of what it would offer */
export function PlanNote({ projectId }: { projectId: string }) {
  const { why } = usePlanLock(projectId)
  const lead = useProjectCrew(projectId).data?.find((m) => m.lead)
  if (why === "closed") return <p>This project is closed, so nothing here can change any more.</p>
  if (why !== "crew") return null
  return (
    <p className="text-text-primary/75">
      Only the Crew changes what this project delivers.{" "}
      <Link to="/projects/$projectId/crew" params={{ projectId }} className={linkClass}>
        See who is on the Crew
      </Link>{" "}
      and ask {lead ? lead.display_name || lead.actor : "one of them"} to add you.
    </p>
  )
}
