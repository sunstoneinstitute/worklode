import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { failure, queryKeys } from "./queries"
import type { components } from "./schema"

// The rule page's reads and its one write (WL-REQ-1756). Every key starts with
// "rules", so accepting a rule refreshes the page and every rule list.

export type RuleDetail = components["schemas"]["RuleDetail"]
export type RuleVersionDetail = components["schemas"]["RuleVersionDetail"]
export type RuleVersion = components["schemas"]["RuleVersion"]

/** A body to read: blocks, with references linked and the rest rendered */
const READING = { as: "blocks", reading: true }

/** A rule's newest version, by any ref that names its number (`WL-RULE-12`) */
export function useRule(ref: string) {
  return useQuery({
    queryKey: ["rules", "detail", ref],
    // A reader accepts the draft they have read, so it does not change under them
    refetchOnWindowFocus: false,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/rules/{id}", { params: { path: { id: ref }, query: READING } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** One version of a rule. `n` undefined asks for nothing. */
export function useRuleVersion(ref: string, n: number | undefined) {
  return useQuery({
    queryKey: ["rules", "version", ref, n],
    enabled: n !== undefined,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/rules/{id}/versions/{n}", { params: { path: { id: ref, n: String(n) }, query: READING } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** A rule's version history, as the server orders it */
export function useRuleVersions(ref: string) {
  return useQuery({
    queryKey: ["rules", "versions", ref],
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/rules/{id}/versions", { params: { path: { id: ref } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** Accepts the draft of a rule the page shows (WL-REQ-1296), and resolves once the page shows the result */
export function useAcceptRule({ ref = "", version, accept }: RuleDetail) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (substantive: boolean) => {
      const { data, error, response } = await api.POST("/api/v1/rules/{id}/accept", { params: { path: { id: ref } }, body: { substantive, version, sha256: accept?.sha256 } })
      if (error) throw failure(error, response)
      return data
    },
    // Accepting as substantive can mint a review task
    onSettled: () =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: ["rules"] }),
        queryClient.invalidateQueries({ queryKey: queryKeys.tasks.all }),
      ]),
  })
}
