import { useCallback } from "react"
import { useCrew, useMe } from "@/api/queries"

/** People by name. An id nobody on the roster has shows as it is. */
export function useNames() {
  const crew = useCrew().data
  return useCallback((actor: string) => crew?.find((c) => c.actor === actor)?.display_name || actor, [crew])
}

/** People by name, and the reader as "you" */
export function useWho() {
  const me = useMe().id
  const name = useNames()
  return useCallback((actor: string) => (actor && actor === me ? "you" : name(actor)), [me, name])
}
