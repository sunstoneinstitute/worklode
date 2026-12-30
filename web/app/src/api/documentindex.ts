import { keepPreviousData, useQuery } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"

/** The `/docs` filters that the server applies. No status means the open documents. */
export interface DocumentIndexFilter {
  status?: string
  project?: string
  kind?: string
  owner?: string
}

/** Every project's documents, without their text, and the statuses a filter can offer */
export function useDocumentIndex({ status, project, kind, owner }: DocumentIndexFilter) {
  return useQuery({
    queryKey: ["docs", "index", { status, project, kind, owner }] as const,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/docs", {
        params: { query: { status, project, kind, owner, hide_terminal: status === undefined } },
      })
      if (error) throw failure(error, response)
      return { docs: data.docs ?? [], statuses: data.statuses ?? [] }
    },
    // Changing a filter keeps the old rows until the new ones arrive
    placeholderData: keepPreviousData,
  })
}
