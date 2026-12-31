import { useCrew, useProjects } from "@/api/queries"
import { AppLink } from "@/components/view/app-link"

/** The people `ids` names, as the crew list calls them. An id that is on no crew, such as an agent's, shows as it is. */
export function People({ ids }: { ids: (string | undefined)[] }) {
  const crew = useCrew().data
  return ids.filter(Boolean).map((id, i) => (
    <span key={id}>
      {i ? ", " : null}
      <span title={id}>{crew?.find((member) => member.actor === id)?.display_name || id}</span>
    </span>
  ))
}

/** A project's name, linked to its Overview. Its id shows until the names are read. */
export function ProjectLink({ id }: { id: string }) {
  const name = useProjects().data?.find((project) => project.id === id)?.name
  return (
    <AppLink href={`/projects/${encodeURIComponent(id)}`} title={id}>
      {name || id}
    </AppLink>
  )
}
