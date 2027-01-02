import { useRef } from "react"
import { type UseQueryResult, useMutation, useQueries, useQueryClient } from "@tanstack/react-query"
import { actAnswered } from "@/hooks/use-aimed"
import type { Watched } from "@/hooks/use-newer"
import { useRefusal } from "@/hooks/use-refusal"
import { covers, headsOf } from "@/review/change"
import { type DiffFile, parseDiff } from "@/review/diff"
import { api } from "./client"
import { type Review, failure, isUnanswered, reviewRead } from "./queries"
import type { components } from "./schema"
import { pageSession } from "./session"

// A change review's reads and writes (WL-REQ-1775): the diffs of its pull
// requests, threads on their lines, and the verdict. queries.ts holds
// useReview, and reviews.ts a project's list.

export type ReviewHead = components["schemas"]["ReviewHead"]
export type ReviewPull = components["schemas"]["ReviewPull"]
export type ReviewRound = components["schemas"]["ReviewRound"]
type ReviewAnchor = components["schemas"]["ReviewAnchor"]
type ReviewRoundInput = components["schemas"]["ReviewRoundInput"]

/** What of an open change review its reader is told about: its commits, and its end (WL-REQ-1997). Comments and verdicts show by themselves. */
export const changeRead = (id: string): Watched<Review> => ({
  ...reviewRead(id),
  mark: ({ state, pulls }) => [state === "closed", ...headsOf(pulls ?? []).map((h) => JSON.stringify(h)).sort()],
  redraws: () => false,
})

export type PullDiffData = { head?: string; files: DiffFile[] }

type Diffs = { results: UseQueryResult<PullDiffData>[]; files: (DiffFile[] | undefined)[] }
// Declared once: useQueries then keeps `files` as it was while no diff changes
const combineDiffs = (results: UseQueryResult<PullDiffData>[]): Diffs => ({ results, files: results.map((r) => r.data?.files) })

const diffKey = (id: string, pull: ReviewPull) => ["review-diff", id, pull.repo, pull.number, pull.head_sha, pull.base_ref]

/**
 * Each pull request's diff, parsed once. A commit's diff never changes, and the
 * route gives the newest one. So every read of the page again, as after a write
 * without an answer, keeps the diff of the commit on screen; `reload` reads one
 * that was of another commit.
 */
export function useReviewDiffs(id: string, pulls: ReviewPull[]) {
  const queryClient = useQueryClient()
  const diffs = useQueries({
    combine: combineDiffs,
    queries: pulls.map((pull) => ({
      queryKey: diffKey(id, pull),
      staleTime: Infinity,
      queryFn: async (): Promise<PullDiffData> => {
        const shown = queryClient.getQueryData<PullDiffData>(diffKey(id, pull))
        if (shown?.head && shown.head === pull.head_sha) return shown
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

/** How many marks of such a write the review holds. One more than before the write means that it was recorded. */
type Trace<V> = (review: Review | undefined, vars: V, me: string) => number

/**
 * One write to a review. `send` ignores a second tap while the first is on its
 * way, and resolves to "sent" once the page shows the result, or to "moved"
 * when the server wrote nothing because the change has other commits now.
 * Anything else is in `failed`, for a `Refusal` beside the control.
 *
 * When the answer is lost, the review tells whether the write was recorded, so
 * that nobody sends a comment twice.
 */
function useReviewWrite<V>(id: string, trace: Trace<V>, write: (vars: V) => Promise<"moved" | void>) {
  const queryClient = useQueryClient()
  const sending = useRef(false)
  const { failed, clear, attempt } = useRefusal()
  const { queryKey, queryFn } = reviewRead(id)
  const mutation = useMutation({
    mutationFn: async (vars: V) => {
      const me = pageSession.reader() ?? ""
      const before = trace(queryClient.getQueryData<Review>(queryKey), vars, me)
      try {
        return await write(vars)
      } catch (error) {
        const now = isUnanswered(error) ? await queryFn().catch(() => undefined) : undefined
        if (!now || trace(now, vars, me) <= before) throw error
      }
    },
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["reviews"] }),
  })
  /** `act` names the write in full, for a refusal that outlives its control */
  const send = async (act: string, vars: V): Promise<"sent" | "moved" | undefined> => {
    if (sending.current) return
    sending.current = true
    let moved = false
    try {
      const done = await attempt(act, async () => {
        moved = (await mutation.mutateAsync(vars)) === "moved"
      })
      return done ? (moved ? "moved" : "sent") : undefined
    } finally {
      sending.current = false
      actAnswered()
    }
  }
  return { send, busy: mutation.isPending, failed, clear }
}

const threadOf = (review: Review | undefined, id: number) => review?.threads?.find((t) => t.id === id)

/**
 * Opens a thread on a line of the diff. `blob` is the file's id in the diff's
 * index line: the blob route reads one repository at the review's base_ref, so
 * a deleted file, or a file of another pull request, falls back to it.
 */
export function useOpenChangeThread(id: string) {
  type Comment = { anchor: ReviewAnchor; blob?: string; intent: string; body: string }
  const trace: Trace<Comment> = (review, { anchor, intent, body }, me) =>
    (review?.threads ?? []).filter((t) => t.author === me && t.intent === intent && t.anchor?.path === anchor.path && t.anchor?.line === anchor.line && t.messages?.[0]?.body?.trim() === body).length
  return useReviewWrite<Comment>(id, trace, async ({ anchor, blob, intent, body }) => {
    const read = await api.GET("/api/v1/reviews/{id}/blob", { params: { path: { id }, query: { path: anchor.path } } })
    const sha = read.data?.sha
    const same = sha && (!read.data?.repo || read.data.repo === anchor.repo) && (!blob || sha.startsWith(blob))
    const blob_sha = same ? sha : blob
    if (!blob_sha) throw read.error ? failure(read.error, read.response) : new Error("the file's version could not be read")
    const { error, response } = await api.POST("/api/v1/reviews/{id}/threads", {
      params: { path: { id } },
      body: { anchor: { ...anchor, blob_sha }, intent, body },
    })
    if (error) throw failure(error, response)
  })
}

export function useReplyChangeThread(id: string) {
  type Reply = { thread: number; body: string }
  const trace: Trace<Reply> = (review, { thread, body }, me) => (threadOf(review, thread)?.messages ?? []).filter((m) => m.author === me && m.body?.trim() === body).length
  return useReviewWrite<Reply>(id, trace, async ({ thread, body }) => {
    const { error, response } = await api.POST("/api/v1/reviews/{id}/threads/{tid}/messages", { params: { path: { id, tid: String(thread) } }, body: { body } })
    if (error) throw failure(error, response)
  })
}

export function useResolveChangeThread(id: string) {
  const trace: Trace<number> = (review, thread) => Number(threadOf(review, thread)?.status === "resolved")
  return useReviewWrite<number>(id, trace, async (thread) => {
    const { error, response } = await api.POST("/api/v1/reviews/{id}/threads/{tid}/resolve", { params: { path: { id, tid: String(thread) } }, body: { status: "resolved" } })
    if (error) throw failure(error, response)
  })
}

/** Sends a verdict on the exact commits in `heads`; a 409 means one has moved and nothing was written */
export function useSubmitRound(id: string) {
  const trace: Trace<ReviewRoundInput> = (review, { verdict, heads }, me) => (review?.rounds ?? []).filter((r) => r.actor === me && r.verdict === verdict && covers(r.heads, heads ?? [])).length
  return useReviewWrite<ReviewRoundInput>(id, trace, async (round) => {
    const { error, response } = await api.POST("/api/v1/reviews/{id}/rounds", { params: { path: { id } }, body: { ...round, client: "web" } })
    if (response.status === 409) return "moved"
    if (error) throw failure(error, response)
  })
}
