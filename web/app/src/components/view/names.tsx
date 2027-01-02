import { useProjects } from "@/api/queries"
import { AppLink } from "@/components/view/app-link"
import { usePersonName } from "@/hooks/use-person-name"
import { shortProjectName } from "@/lib/words"

/** The people `ids` names, as the crew list calls them */
export function People({ ids }: { ids: (string | undefined)[] }) {
  const name = usePersonName()
  return ids.filter(Boolean).map((id, i, all) => (
    <span key={id} className="min-w-0">
      {i === 0 ? null : i === all.length - 1 ? " and " : ", "}
      <span title={id}>{name(id!)}</span>
    </span>
  ))
}

/** A project's short name, linked to its Overview. Its id shows until the names are read. */
export function ProjectLink({ id }: { id: string }) {
  const name = useProjects().data?.find((project) => project.id === id)?.name
  return (
    <AppLink href={`/projects/${encodeURIComponent(id)}`} title={id}>
      {shortProjectName(name) || id}
    </AppLink>
  )
}
