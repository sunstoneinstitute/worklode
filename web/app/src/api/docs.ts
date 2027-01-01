import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import type { Watched } from "@/hooks/use-newer"
import { api } from "./client"
import { failure, queryKeys, readAgain } from "./queries"
import type { components } from "./schema"

// The document page's reads and writes (WL-REQ-1757). Every key starts with
// "docs", so accepting a document refreshes its page and every document list.

export type DocPage = components["schemas"]["DocPage"]
export type DocVersionPage = components["schemas"]["DocVersionPage"]
export type DocText = components["schemas"]["DocText"]
export type DocTextSection = components["schemas"]["DocTextSection"]
export type DocTextAmendment = components["schemas"]["DocTextAmendment"]
export type DocDraft = components["schemas"]["DocDraft"]
export type DocView = "published" | "drafts" | "changes" | "revision"
/** What a document's page shows: its text in one view, the one it opens on when undefined, or the stored source */
export type DocShown = DocView | "source" | undefined

/** A document by its address, or by id when it has none: it was deleted, or never got a number */
export type DocAddress = { project: string; kind: "spec" | "plan"; number: number } | { id: number }

/** What the page reads, and what of it its reader is told about when it changes (WL-REQ-1997) */
export function docPageRead(address: DocAddress, shown: DocShown): Watched<DocPage> {
  return {
    queryKey: ["docs", "page", address, shown ?? ""],
    queryFn: async () => {
      const text = shown === "source" ? { body: shown } : { view: shown }
      const { data, error, response } = await api.GET("/api/v1/docs/page", { params: { query: { ...address, ...text } } })
      if (error) throw failure(error, response)
      return data
    },
    mark: ({ version, status, title, body, text, candidate, drafts }) => [
      version,
      status,
      title,
      body,
      // The hash of what accepting the candidate puts into force
      candidate?.accept?.sha256,
      (drafts?.rules ?? []).map(({ rule, version, sha256 }) => [rule, version, sha256]),
      // Amendments in force are in the text the reader reads, and not in the body
      (text?.sections ?? []).map(({ amendments }) => amendedText(amendments)),
    ],
    redraws: ({ view }) => view === "changes" || view === "revision",
  }
}

const amendedText = (amendments: DocTextAmendment[] = []): unknown[] => amendments.map(({ ref, heading, blocks, amendments }) => [ref, heading, blocks, amendedText(amendments)])

/** A document as its page shows it */
export function useDocPage(address: DocAddress, shown: DocShown) {
  const { queryKey, queryFn } = docPageRead(address, shown)
  return useQuery({
    queryKey,
    // A reader accepts the drafts they have read, so the text does not change
    // under them. A write reads it again, and so does opening the page.
    // ChangeNotice says when there is a newer one.
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    // The text on screen stays until the other one is here
    placeholderData: (old, query) => (JSON.stringify(query?.queryKey[2]) === JSON.stringify(address) ? old : undefined),
    queryFn,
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

/** A version by its number, the text as it stands, that with its rules' drafts in place, or the open candidate revision */
export type DocTextName = number | "published" | "drafts" | "candidate"

/**
 * One whole text of a document as blocks, to compare with another (WL-REQ-1911,
 * WL-REQ-1924). `sha` is the hash the page sends to accept that text: it
 * changes with the text, so a copy read before the page is not shown for it.
 */
export function useDocBlocks(id: number, which: DocTextName, sha?: string) {
  return useQuery({
    queryKey: ["docs", "blocks", id, which, sha],
    refetchOnWindowFocus: false, // as useDocPage
    refetchOnReconnect: false,
    queryFn: async () => {
      const query = { as: "blocks", reading: true }
      const path = { id: String(id) }
      const { data, error, response } =
        typeof which === "number"
          ? await api.GET("/api/v1/docs/{id}/versions/{n}", { params: { path: { ...path, n: String(which) }, query } })
          : await api.GET("/api/v1/docs/{id}", { params: { path, query: { ...query, body: which === "published" ? undefined : which } } })
      if (error) throw failure(error, response)
      return { blocks: data.blocks ?? [], sha: data.body_sha256 }
    },
  })
}

// A document's state shows on the task, project and rule pages too: accepting
// a plan creates its tasks, and accepting a spec accepts its rules.
const SHOWN_ON = [["docs"], ["rules"], ["approvals"], queryKeys.tasks.all, queryKeys.projects.all]

function useDocWrite<V, R = void>(mutationFn: (value: V) => Promise<R>) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn,
    onSettled: async (result, error) => {
      const now = await readAgain(queryClient, error, SHOWN_ON)
      if (result && typeof result === "object" && "changed" in result) Object.assign(result, { now })
    },
  })
}

/** Accepts a draft document as the page read it, with the drafts the page names (WL-REQ-1296, WL-REQ-1925) */
export function useAcceptDoc(page: DocPage) {
  return useDocWrite<void>(async () => {
    const { error, response } = await api.POST("/api/v1/docs/{id}/accept", {
      params: { path: { id: String(page.id) } },
      body: { version: page.version, sha256: page.accept?.sha256 },
    })
    if (error) throw failure(error, response)
  })
}

/** Lands the open candidate revision as the document's next version, as the page read it (WL-REQ-219) */
export function useAcceptCandidate(page: DocPage) {
  return useDocWrite<void>(async () => {
    const { error, response } = await api.POST("/api/v1/docs/{id}/revision/accept", {
      params: { path: { id: String(page.id) } },
      body: { version: page.version, sha256: page.candidate?.accept?.sha256 },
    })
    if (error) throw failure(error, response)
  })
}

/** The drafts that landed, or the rules whose newest text is not the one sent: then nothing did, and `now` says what the page shows since */
export type AcceptedDrafts = { count: number; specs: components["schemas"]["DocVersionRef"][] } | { changed: string[]; now?: string }

/** Accepts drafts of rules a spec arranges, all or none, each as the page showed it (WL-REQ-1925) */
export function useAcceptDrafts(id: number) {
  return useDocWrite<DocDraft[], AcceptedDrafts>(async (drafts) => {
    const rules = drafts.map(({ rule, version, sha256 }) => ({ rule, version, sha256 }))
    const { data, error, response } = await api.POST("/api/v1/docs/{id}/rules/accept", { params: { path: { id: String(id) } }, body: { rules } })
    if (data) return { count: data.rules?.length ?? 0, specs: data.specs ?? [] }
    if (response.status === 409 && error && "rules" in error && error.rules) return { changed: error.rules }
    throw failure(error, response)
  })
}

/** Publishes the draft tasks of a plan as the page lists them (WL-REQ-1925), as `lode task publish` does */
export function usePublishTasks(page: DocPage) {
  return useDocWrite<void>(async () => {
    const { error, response } = await api.POST("/api/v1/projects/{id}/tasks/publish", {
      params: { path: { id: page.project ?? "" } },
      body: { plan: page.id, sha256: page.publish?.sha256 },
    })
    if (error) throw failure(error, response)
  })
}
