import { keepPreviousData, useQuery } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"

/** What is waiting on the caller, ranked (WL-REQ-347), read again on every visit */
export function useInbox() {
  return useQuery({
    queryKey: ["inbox", "items"],
    staleTime: 0,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/inbox")
      if (error) throw failure(error, response)
      return data.buckets ?? []
    },
  })
}

/**
 * Whether anything is waiting on the caller (WL-REQ-333). It asks once per
 * page: the path is in the key, and the last answer shows until the next one
 * arrives. A failed read says no, so the header never breaks a page.
 */
export function useInboxIndicator(pathname: string) {
  const indicator = useQuery({
    queryKey: ["inbox", "indicator", pathname],
    staleTime: 0,
    placeholderData: keepPreviousData,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/inbox/indicator")
      if (error) throw failure(error, response)
      return data.has_items ?? false
    },
  })
  return indicator.data ?? false
}
