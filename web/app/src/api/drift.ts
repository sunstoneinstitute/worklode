import { useQuery } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"

/** Everything the Drift page shows, in one read (WL-REQ-1362) */
export function useDriftBoard() {
  return useQuery({
    queryKey: ["drift", "board"] as const,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/drift/board")
      if (error) throw failure(error, response)
      return data
    },
  })
}
