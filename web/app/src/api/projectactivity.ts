import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"

/** A project's recorded events, newest first, page by page. `kind` is one of the values the server names. */
export function useProjectActivity(projectId: string, kind: string | undefined) {
  return useInfiniteQuery({
    queryKey: ["projects", projectId, "activity", { kind }] as const,
    queryFn: async ({ pageParam }) => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/activity", {
        params: { path: { id: projectId }, query: { kind, before: pageParam } },
      })
      if (error) throw failure(error, response)
      return data
    },
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (last) => last.next_before || undefined,
    // Changing the filter keeps the old rows until the new ones arrive
    placeholderData: keepPreviousData,
  })
}
