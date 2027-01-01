import { useCrew } from "@/api/queries"

/** Names a person as the crew list does. An id that is on no crew, such as an agent's, stays as it is. */
export function usePersonName() {
  const crew = useCrew().data
  return (id: string) => crew?.find((member) => member.actor === id)?.display_name || id
}
