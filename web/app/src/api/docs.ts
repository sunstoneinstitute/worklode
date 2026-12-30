import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { failure, queryKeys } from "./queries"
import type { components } from "./schema"

// The document page's reads and writes (WL-REQ-1757). Every key starts with
// "docs", so accepting a document refreshes its page and every document list.

export type DocPage = components["schemas"]["DocPage"]
export type DocVersionPage = components["schemas"]["DocVersionPage"]
export type DocText = components["schemas"]["DocText"]
export type DocTextSection = components["schemas"]["DocTextSection"]
export type DocTextAmendment = components["schemas"]["DocTextAmendment"]

/** A document by its address, or by id when it has none: it was deleted, or never got a number */
export type DocAddress = { project: string; kind: "spec" | "plan"; number: number } | { id: number }

/** A document as its page shows it. `source` asks for the stored text, with no amendment folded in. */
export function useDocPage(address: DocAddress, source: boolean) {
  return useQuery({
    queryKey: ["docs", "page", address, source],
    // The text on screen stays until the other one is here
    placeholderData: (shown, query) => (JSON.stringify(query?.queryKey[2]) === JSON.stringify(address) ? shown : undefined),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/docs/page", { params: { query: { ...address, body: source ? "source" : undefined } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** One version of a document, current or past */
export function useDocVersionPage(address: DocAddress, version: number) {
  return useQuery({
    queryKey: ["docs", "version", address, version],
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/docs/page/version", { params: { query: { ...address, version } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/**
 * One whole text of a document as blocks, to compare with another: a version
 * by its number, or the open candidate revision (WL-REQ-1911).
 */
export function useDocBlocks(id: number, which: number | "candidate") {
  return useQuery({
    queryKey: ["docs", "blocks", id, which],
    queryFn: async () => {
      const query = { as: "blocks", reading: true }
      const path = { id: String(id) }
      const { data, error, response } =
        which === "candidate"
          ? await api.GET("/api/v1/docs/{id}", { params: { path, query: { ...query, body: "candidate" } } })
          : await api.GET("/api/v1/docs/{id}/versions/{n}", { params: { path: { ...path, n: String(which) }, query } })
      if (error) throw failure(error, response)
      return { blocks: data.blocks ?? [], sha: data.body_sha256 }
    },
  })
}

// A document's state shows on the task, project and rule pages too: accepting
// a plan creates its tasks, and accepting a spec accepts its rules.
function useDocWrite<V>(mutationFn: (value: V) => Promise<unknown>) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn,
    onSettled: () =>
      Promise.all(
        [["docs"], ["rules"], ["approvals"], queryKeys.tasks.all, queryKeys.projects.all].map((queryKey) => queryClient.invalidateQueries({ queryKey })),
      ),
  })
}

export function useAcceptDoc(id: number) {
  return useDocWrite<void>(async () => {
    const { error, response } = await api.POST("/api/v1/docs/{id}/accept", { params: { path: { id: String(id) } } })
    if (error) throw failure(error, response)
  })
}

/** Lands the open candidate revision as the document's next version (WL-REQ-219) */
export function useAcceptCandidate(id: number) {
  return useDocWrite<void>(async () => {
    const { error, response } = await api.POST("/api/v1/docs/{id}/revision/accept", { params: { path: { id: String(id) } } })
    if (error) throw failure(error, response)
  })
}

/** Publishes every draft task of a plan, as `lode task publish` does */
export function usePublishTasks(project: string, plan: number) {
  return useDocWrite<void>(async () => {
    const { error, response } = await api.POST("/api/v1/projects/{id}/tasks/publish", { params: { path: { id: project } }, body: { plan } })
    if (error) throw failure(error, response)
  })
}
