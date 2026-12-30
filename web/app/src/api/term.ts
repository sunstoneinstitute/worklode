import { useQuery } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"
import type { components } from "./schema"

export type TermDetail = components["schemas"]["TermDetail"]

/**
 * A term as a project resolves it: its own definition, or the instance
 * glossary's (WL-REQ-1368). The key starts with "rules", since a term is a
 * definition rule and changes with it.
 */
export function useTerm(projectId: string, slug: string) {
  return useQuery({
    queryKey: ["rules", "term", projectId, slug],
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/terms/{slug}", {
        params: { path: { id: projectId, slug }, query: { as: "blocks", reading: true } },
      })
      if (error) throw failure(error, response)
      return data
    },
  })
}
