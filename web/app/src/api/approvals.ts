import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { HttpError, failure, readAgain } from "./queries"
import type { components, paths } from "./schema"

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

/** What a decision sends: the verdict, why, and what it is about: the version, a document's text, and the note of an impact review */
function decideBody(approval: Approval, verdict: Verdict, note: string): components["schemas"]["DecideApprovalInput"] {
  return { verdict, note: note.trim() || undefined, revision: approval.subject_revision, text_sha256: approval.text_sha256, note_sha256: approval.note_sha256 }
}

/**
 * Decides one approval, as it stands in `approval`. A decision moves documents,
 * tasks, the brief and the inbox as well, so everything on screen is read again,
 * after a refusal too: a 409 means the approval changed under the viewer.
 */
export function useDecideApproval() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async ({ approval, verdict, note = "" }: { approval: Approval; verdict: Verdict; note?: string }) => {
      const { data, error, response } = await api.POST("/api/v1/approvals/{id}/decide", {
        params: { path: { id: String(approval.id) } },
        body: decideBody(approval, verdict, note),
      })
      if (error) throw failure(error, response)
      return data
    },
    onSettled: (_, error) => readAgain(queryClient, error),
  })
}

/** Writes the note on an open impact review: what the upstream change means here. `revision` is the change the writer read about, `note_sha256` the note they saw, or that there was none. */
export function useNoteApproval(id: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (body: components["schemas"]["ApprovalNoteInput"]) => {
      const { data, error, response } = await api.POST("/api/v1/approvals/{id}/note", { params: { path: { id } }, body })
      if (error) throw failure(error, response)
      return data
    },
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
    mutationFn: async ({ deliverable, name, ...who }: { deliverable: string; name: string; role?: string; actor?: string }) => {
      const { data, error, response } = await api.POST("/api/v1/approvals", {
        body: { entity_kind: "deliverable", entity_id: deliverable, lane: name, ...who },
      })
      if (error) throw failure(error, response)
      if (response.status === 200) throw new HttpError(409, `this deliverable already has a sign-off called “${name}”: choose another name`)
      return data
    },
    onSettled: (_, error) => readAgain(queryClient, error),
  })
}

/**
 * Withdraws a sign-off that was asked for by hand (WL-REQ-1607). The approval
 * is gone afterwards, so `onWithdrawn` runs before the page is read again.
 */
export function useWithdrawApproval(onWithdrawn?: () => unknown) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async ({ id, reason }: { id: number; reason: string }) => {
      const { data, error, response } = await api.POST("/api/v1/approvals/{id}/withdraw", { params: { path: { id: String(id) } }, body: { reason } })
      if (error) throw failure(error, response)
      return data
    },
    onSuccess: () => onWithdrawn?.(),
    onSettled: (_, error) => readAgain(queryClient, error),
  })
}
