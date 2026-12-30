import { useRef } from "react"
import { type UseQueryResult, useMutation, useQueries, useQueryClient } from "@tanstack/react-query"
import { type DiffFile, parseDiff } from "@/review/diff"
import { api } from "./client"
import { failure } from "./queries"
import type { components } from "./schema"

// A change review's reads and writes (WL-REQ-1775): the diffs of its pull
// requests, threads on their lines, and the verdict. queries.ts holds
// useReview, and reviews.ts a project's list.

export type ReviewHead = components["schemas"]["ReviewHead"]
export type ReviewPull = components["schemas"]["ReviewPull"]
export type ReviewRound = components["schemas"]["ReviewRound"]
type ReviewAnchor = components["schemas"]["ReviewAnchor"]
type ReviewRoundInput = components["schemas"]["ReviewRoundInput"]

export type PullDiffData = { head?: string; files: DiffFile[] }

type Diffs = { results: UseQueryResult<PullDiffData>[]; files: (DiffFile[] | undefined)[] }
// Declared once: useQueries then keeps `files` as it was while no diff changes
const combineDiffs = (results: UseQueryResult<PullDiffData>[]): Diffs => ({ results, files: results.map((r) => r.data?.files) })

const diffKey = (id: string, pull: ReviewPull) => ["review-diff", id, pull.repo, pull.number, pull.head_sha, pull.base_ref]

/**
 * Each pull request's diff, parsed once. A commit's diff never changes, so
 * nothing refetches it behind the reader's back; `reload` reads it again.
 */
export function useReviewDiffs(id: string, pulls: ReviewPull[]) {
  const queryClient = useQueryClient()
  const diffs = useQueries({
    combine: combineDiffs,
    queries: pulls.map((pull) => ({
      queryKey: diffKey(id, pull),
      staleTime: Infinity,
      queryFn: async (): Promise<PullDiffData> => {
        const { data, error, response } = await api.GET("/api/v1/reviews/{id}/diff", {
          params: { path: { id }, query: { repo: pull.repo, number: pull.number } },
        })
        if (error) throw failure(error, response)
        return { head: data.head_sha || undefined, files: parseDiff(data.diff ?? "") }
      },
    })),
  })
  return { ...diffs, reload: () => queryClient.invalidateQueries({ queryKey: ["review-diff", id] }) }
}

/**
 * One write to a review, refetching it afterwards. `send` ignores a second tap
 * while the first is on its way ("busy"), and resolves to "sent" once the page
 * shows the result, or to the error.
 */
function useReviewWrite<V, R>(write: (vars: V) => Promise<R>) {
  const queryClient = useQueryClient()
  const sending = useRef(false)
  const mutation = useMutation({
    mutationFn: write,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["reviews"] }),
  })
  const send = async (vars: V): Promise<"sent" | "busy" | Error> => {
    if (sending.current) return "busy"
    sending.current = true
    try {
      await mutation.mutateAsync(vars)
      return "sent"
    } catch (error) {
      return error as Error
    } finally {
      sending.current = false
    }
  }
  return { send, busy: mutation.isPending, error: mutation.error, reset: mutation.reset }
}

/**
 * Opens a thread on a line of the diff. `blob` is the file's id in the diff's
 * index line: the blob route reads one repository at the review's base_ref, so
 * a deleted file, or a file of another pull request, falls back to it.
 */
export function useOpenChangeThread(id: string) {
  return useReviewWrite(async ({ anchor, blob, intent, body }: { anchor: ReviewAnchor; blob?: string; intent: string; body: string }) => {
    const read = await api.GET("/api/v1/reviews/{id}/blob", { params: { path: { id }, query: { path: anchor.path } } })
    const sha = read.data?.sha
    const same = sha && (!read.data?.repo || read.data.repo === anchor.repo) && (!blob || sha.startsWith(blob))
    const blob_sha = same ? sha : blob
    if (!blob_sha) throw read.error ? failure(read.error, read.response) : new Error("the file's version could not be read")
    const { data, error, response } = await api.POST("/api/v1/reviews/{id}/threads", {
      params: { path: { id } },
      body: { anchor: { ...anchor, blob_sha }, intent, body },
    })
    if (error) throw failure(error, response)
    return data
  })
}

export function useReplyChangeThread(id: string) {
  return useReviewWrite(async ({ thread, body }: { thread: number; body: string }) => {
    const { data, error, response } = await api.POST("/api/v1/reviews/{id}/threads/{tid}/messages", { params: { path: { id, tid: String(thread) } }, body: { body } })
    if (error) throw failure(error, response)
    return data
  })
}

export function useResolveChangeThread(id: string) {
  return useReviewWrite(async (thread: number) => {
    const { data, error, response } = await api.POST("/api/v1/reviews/{id}/threads/{tid}/resolve", { params: { path: { id, tid: String(thread) } }, body: { status: "resolved" } })
    if (error) throw failure(error, response)
    return data
  })
}

/** Sends a verdict on the exact commits in `heads`; a 409 means one has moved and nothing was written */
export function useSubmitRound(id: string) {
  return useReviewWrite(async (round: ReviewRoundInput) => {
    const { data, error, response } = await api.POST("/api/v1/reviews/{id}/rounds", { params: { path: { id } }, body: { ...round, client: "web" } })
    if (error) throw failure(error, response)
    return data
  })
}
