import { type QueryClient, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { LostAnswer, failure, isUnanswered, readAgain } from "./queries"
import type { components, paths } from "./schema"
import { pageSession } from "./session"

export type Approval = components["schemas"]["AwaitingApproval"]
export type ApprovalDetail = components["schemas"]["ApprovalDetail"]
export type ApprovalHistoryEntry = components["schemas"]["ApprovalHistoryEntry"]
export type Verdict = "approve" | "request_changes" | "reject"
type ListParams = paths["/api/v1/approvals"]["get"]["parameters"]["query"]

/** Approvals in one state, oldest first; awaiting when no state is named. Each says who it waits on and whether the viewer may decide it. */
export function useApprovals(params: ListParams = {}) {
  return useQuery({
    queryKey: ["approvals", "list", params],
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/approvals", { params: { query: params } })
      if (error) throw failure(error, response)
      return data.approvals ?? []
    },
  })
}

/** One approval with its entity, history and references (WL-REQ-1766) */
export function useApproval(id: string) {
  return useQuery({
    queryKey: ["approvals", "detail", id],
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/approvals/{id}", { params: { path: { id } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

const LEAVES: Record<Verdict, string> = { approve: "approved", request_changes: "changes_requested", reject: "rejected" }

/** Whether `now` carries the decision that the reader sent when the approval stood as in `before` */
function isDecidedAs(now: Approval, before: Approval, verdict: Verdict, note = "") {
  return (
    now.state === LEAVES[verdict] && now.resolving_actor === pageSession.reader() && (now.decision_note ?? "") === note.trim() && now.resolved_at !== before.resolved_at
  )
}

/** The approval, as far as one can be read */
async function look(id: string) {
  const { data } = await api.GET("/api/v1/approvals/{id}", { params: { path: { id } } }).catch(() => ({ data: undefined }))
  return data
}

/** By write, "decide 7": stops waiting to see whether the last one was recorded */
const waiting = new Map<string, () => void>()

/**
 * Sends a write about one approval. When its answer is lost, the approval itself
 * tells whether it was recorded. If it was, the write is done like any other. If
 * that cannot be told now, it throws a `LostAnswer`, and looks again whenever the
 * page has read anything, until the reader sends it again. The server can refuse
 * it then because the first one was recorded, so the approval has the last word.
 */
async function sendSurely<T>(queryClient: QueryClient, act: "decide" | "note", id: string, send: () => Promise<T>, isRecorded: (now: Approval) => boolean) {
  const key = `${act} ${id}`
  const again = waiting.get(key)
  again?.()
  try {
    return await send()
  } catch (error) {
    const unanswered = isUnanswered(error)
    if (!unanswered && !again) throw error
    const now = await look(id)
    if (now && isRecorded(now)) return now
    throw unanswered ? new LostAnswer(error as Error, seenLater(queryClient, key, id, isRecorded)) : error
  }
}

function seenLater(queryClient: QueryClient, key: string, id: string, isRecorded: (now: Approval) => boolean) {
  return new Promise<void>((resolve) => {
    let looking = false
    const check = (now?: Approval) => {
      if (!now || !isRecorded(now)) return
      stop()
      resolve()
    }
    const unsubscribe = queryClient.getQueryCache().subscribe((event) => {
      if (event.type !== "updated" || event.action.type !== "success") return
      const read = event.query.queryKey[0] === "approvals" ? (event.query.state.data as Approval | Approval[]) : []
      const now = [read].flat().find((approval) => String(approval.id) === id)
      if (now || looking) return check(now)
      // A list of what is open does not show what was decided, and neither does the page of a document
      looking = true
      void look(id).then((found) => {
        looking = false
        if (waiting.get(key) === stop) check(found)
      })
    })
    const stop = () => {
      unsubscribe()
      if (waiting.get(key) === stop) waiting.delete(key)
    }
    waiting.set(key, stop)
  })
}

/** What a decision sends: the verdict, why, the version and the text it is about, and the decision it replaces */
function decideBody(approval: Approval, verdict: Verdict, note: string): components["schemas"]["DecideApprovalInput"] {
  return { verdict, note: note.trim() || undefined, revision: approval.subject_revision, text_sha256: approval.text_sha256, decision_sha256: approval.decision_sha256 }
}

/**
 * Decides one approval, as it stands in `approval`. A decision moves documents,
 * tasks, the brief and the inbox as well, so everything on screen is read again,
 * after a refusal too: a 409 means the approval changed under the viewer.
 */
export function useDecideApproval() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ approval, verdict, note = "" }: { approval: Approval; verdict: Verdict; note?: string }) => {
      const id = String(approval.id)
      return sendSurely(
        queryClient,
        "decide",
        id,
        async () => {
          const { data, error, response } = await api.POST("/api/v1/approvals/{id}/decide", { params: { path: { id } }, body: decideBody(approval, verdict, note) })
          if (error) throw failure(error, response)
          return data
        },
        (now) => isDecidedAs(now, approval, verdict, note),
      )
    },
    onSettled: (_, error) => readAgain(queryClient, error),
  })
}

/** Writes the note on an open impact review: what the upstream change means here */
export function useNoteApproval(id: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (note: string) =>
      sendSurely(
        queryClient,
        "note",
        id,
        async () => {
          const { data, error, response } = await api.POST("/api/v1/approvals/{id}/note", { params: { path: { id } }, body: { note } })
          if (error) throw failure(error, response)
          return data
        },
        (now) => now.note?.trim() === note.trim(),
      ),
    onSettled: () => queryClient.invalidateQueries({ queryKey: ["approvals"] }),
  })
}
