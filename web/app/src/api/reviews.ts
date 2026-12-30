import { useQuery } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"
import type { Review } from "./queries"

/** A project's reviews, the ones opened first first; `open` leaves out the closed ones */
export function useProjectReviews(project: string, open = false) {
  return useQuery({
    queryKey: ["reviews", "project", project, open],
    queryFn: async (): Promise<Review[]> => {
      const { data, error, response } = await api.GET("/api/v1/reviews", { params: { query: { project, open } } })
      if (error) throw failure(error, response)
      return data ?? []
    },
  })
}
