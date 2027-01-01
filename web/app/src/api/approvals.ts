import { type Query, type QueryClient, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { HttpError, LostAnswer, failure, isUnanswered, onceRecorded, readAgain } from "./queries"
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

type Row = components["schemas"]["Approval"]

/** Tells from what stands now whether a write was recorded */
interface Proof {
  /** Asks the server. False also when it cannot be asked now. */
  look: () => Promise<boolean>
  /** Whether approvals that the page has just read show it */
  shows?: (rows: Row[]) => boolean
}

/** The approvals in what the page has read: on their own, in an idea's dossier, or on the path of a project's deliverables */
function approvalsIn({ queryKey, state }: Query): Row[] {
  if (queryKey[0] === "approvals") return [state.data as Row | Row[]].flat()
  const { approvals, deliverables } = (state.data ?? {}) as { approvals?: Row[] | null; deliverables?: components["schemas"]["PublishGate"][] | null }
  return approvals ?? (Array.isArray(deliverables) ? deliverables.flatMap((gate) => [...(gate.sign_offs ?? []), ...(gate.impact ?? [])]) : [])
}

/** The approval as it stands: null when there is none any more, undefined when it cannot be read now */
async function look(id: string): Promise<Approval | null | undefined> {
  try {
    const { data, response } = await api.GET("/api/v1/approvals/{id}", { params: { path: { id } } })
    return data ?? (response.status === 404 ? null : undefined)
  } catch {
    return undefined
  }
}

/** For a write that changes one approval, which then `carries` it */
const inApproval = (id: string, carries: (now: Row) => boolean): Proof => ({
  shows: (rows) => rows.some((row) => String(row.id) === id && carries(row)),
  look: async () => {
    const now = await look(id)
    return !!now && carries(now)
  },
})

/** By write, "decide 7": stops waiting to see whether the last one was recorded */
const waiting = new Map<string, () => void>()

/**
 * Sends a write about an approval. When its answer is lost, what stands now
 * tells whether it was recorded (`proof`). If it was, the write is done like any
 * other, though without an answer to give. If that cannot be told now, it throws
 * a `LostAnswer`, and looks again whenever the page has read anything, until the
 * reader sends it again. The server can refuse it then because the first one was
 * recorded, so what stands has the last word.
 */
async function sendSurely<T>(queryClient: QueryClient, write: string, proof: Proof, send: () => Promise<T>): Promise<T | undefined> {
  const again = waiting.get(write)
  again?.()
  try {
    return await send()
  } catch (error) {
    const unanswered = isUnanswered(error)
    if (!unanswered && !again) throw error
    if (await proof.look()) return undefined
    throw unanswered ? seenLater(queryClient, write, proof, error as Error) : error
  }
}

function seenLater(queryClient: QueryClient, write: string, { look, shows }: Proof, error: Error) {
  let found = false
  let looking: Promise<void> | undefined
  let settle = () => {}
  const recorded = new Promise<void>((resolve) => {
    settle = resolve
  })
  const stop = () => {
    unsubscribe()
    if (waiting.get(write) === stop) waiting.delete(write)
  }
  const tell = (is: boolean) => {
    if (!is || waiting.get(write) !== stop) return
    found = true
    stop()
    settle()
  }
  const unsubscribe = queryClient.getQueryCache().subscribe((event) => {
    if (event.type !== "updated" || event.action.type !== "success") return
    if (shows?.(approvalsIn(event.query))) return tell(true)
    // A list of what is open does not show what was decided, and neither does the page of a document
    looking ??= look().then((is) => {
      looking = undefined
      tell(is)
    })
  })
  waiting.set(write, stop)
  return new LostAnswer(error, recorded, async () => {
    await looking
    return found
  })
}

const LEAVES: Record<Verdict, string> = { approve: "approved", request_changes: "changes_requested", reject: "rejected" }

/** A decision on an approval as it stood on the page: its version, and the text, the note and the decision that the reader saw with it */
export interface Decision {
  approval: Pick<Approval, "id" | "subject_revision" | "text_sha256" | "note_sha256" | "decision_sha256" | "resolved_at">
  verdict: Verdict
  note?: string
}

/** Sends one decision, the same way for every kind of approval. It names what the page showed, so that the server refuses it when that has changed. */
export function decideApproval(queryClient: QueryClient, { approval, verdict, note: typed = "" }: Decision) {
  const id = String(approval.id)
  const note = typed.trim()
  const mine = (now: Row) =>
    now.state === LEAVES[verdict] && now.resolving_actor === pageSession.reader() && (now.decision_note ?? "") === note && now.resolved_at !== approval.resolved_at
  return sendSurely(queryClient, `decide ${id}`, inApproval(id, mine), async () => {
    const { subject_revision: revision, text_sha256, note_sha256, decision_sha256 } = approval
    const { data, error, response } = await api.POST("/api/v1/approvals/{id}/decide", {
      params: { path: { id } },
      body: { verdict, note: note || undefined, revision, text_sha256, note_sha256, decision_sha256 },
    })
    if (error) throw failure(error, response)
    return data
  })
}

/**
 * Decides one approval, as it stands in `approval`. A decision moves documents,
 * tasks, the brief and the inbox as well, so everything on screen is read again,
 * after a refusal too: a 409 means the approval changed under the viewer.
 */
export function useDecideApproval() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (decision: Decision) => decideApproval(queryClient, decision),
    onSettled: (_, error) => readAgain(queryClient, error),
  })
}

/** The note on an open impact review: what the upstream change means here. `revision` is the change the writer read about, `note_sha256` the note they saw, or that there was none. */
export type ImpactNote = components["schemas"]["ApprovalNoteInput"] & { id: number }

export function noteApproval(queryClient: QueryClient, { id: number, ...body }: ImpactNote) {
  const id = String(number)
  return sendSurely(queryClient, `note ${id}`, inApproval(id, (now) => !!body.note && now.note?.trim() === body.note.trim()), async () => {
    const { data, error, response } = await api.POST("/api/v1/approvals/{id}/note", { params: { path: { id } }, body })
    if (error) throw failure(error, response)
    return data
  })
}

export function useNoteApproval() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (note: ImpactNote) => noteApproval(queryClient, note),
    onSettled: (_, error) => readAgain(queryClient, error, [["approvals"]]),
  })
}

/**
 * Asks for one more sign-off on a deliverable, by hand, beside the ones the
 * review flow asks for. The server answers with the one that is there already
 * when the name is taken; nothing was added then, so that is a refusal here.
 */
export function useAddSignOff() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ deliverable, name, ...who }: { deliverable: string; name: string; role?: string; actor?: string }) => {
      const mine = (row: Row) =>
        row.entity_id === deliverable &&
        row.lane === name &&
        row.created_by === pageSession.reader() &&
        (row.required_role ?? "") === (who.role ?? "") &&
        (row.required_actor ?? "") === (who.actor ?? "")
      const proof: Proof = {
        shows: (rows) => rows.some(mine),
        look: async () => {
          const { data } = await api.GET("/api/v1/deliverables/{id}/publish-gate", { params: { path: { id: deliverable } } }).catch(() => ({ data: undefined }))
          return !!data?.sign_offs?.some(mine)
        },
      }
      return sendSurely(queryClient, `add ${name} to ${deliverable}`, proof, async () => {
        const { data, error, response } = await api.POST("/api/v1/approvals", {
          body: { entity_kind: "deliverable", entity_id: deliverable, lane: name, ...who },
        })
        if (error) throw failure(error, response)
        if (response.status === 200) throw new HttpError(409, `this deliverable already has a sign-off called “${name}”: choose another name`)
        return data
      })
    },
    onSettled: (_, error) => readAgain(queryClient, error),
  })
}

/**
 * Withdraws a sign-off that was asked for by hand (WL-REQ-1607). The approval
 * is gone afterwards, which also tells that a withdrawal without an answer was
 * recorded. So `onWithdrawn` runs before the page is read again.
 */
export function useWithdrawApproval(onWithdrawn?: () => unknown) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ id: number, reason }: { id: number; reason: string }) => {
      const id = String(number)
      return sendSurely(queryClient, `withdraw ${id}`, { look: async () => (await look(id)) === null }, async () => {
        const { data, error, response } = await api.POST("/api/v1/approvals/{id}/withdraw", { params: { path: { id } }, body: { reason } })
        if (error) throw failure(error, response)
        return data
      })
    },
    onSuccess: () => onWithdrawn?.(),
    onError: (error) => onceRecorded(error, () => onWithdrawn?.()),
    onSettled: (_, error) => readAgain(queryClient, error),
  })
}
