import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"

const homeKey = ["home"] as const

/** The caller's projects and Morning Brief (WL-REQ-346), read again on every visit */
export function useHome() {
  return useQuery({
    queryKey: homeKey,
    staleTime: 0,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/home")
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** Moves the caller's brief boundary to the cutoff they read (WL-REQ-1768), then reads Home again */
export function useReviewBrief() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (cutoff: number) => {
      const { error, response } = await api.POST("/api/v1/home/reviewed", { body: { cutoff } })
      if (error) throw failure(error, response)
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: homeKey }),
  })
}
