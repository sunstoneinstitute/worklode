import { keepPreviousData, useQuery } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"

/** Every project's deliverables that match the filter, and the states it can take */
export function useDeliveries({ project, state }: { project?: string; state?: string }) {
  return useQuery({
    queryKey: ["deliverables", "all", { project, state }] as const,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/deliverables", { params: { query: { project, state } } })
      if (error) throw failure(error, response)
      return { deliveries: data.deliveries ?? [], states: data.states ?? [] }
    },
    // Changing a filter keeps the old rows until the new ones arrive
    placeholderData: keepPreviousData,
  })
}
