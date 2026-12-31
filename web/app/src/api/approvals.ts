import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { api } from "./client"
import { HttpError, failure } from "./queries"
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

/** What a decision sends: the verdict, why, and the version on screen, so a version that has moved on since is refused */
function decideBody(approval: Approval, verdict: Verdict, note: string): components["schemas"]["DecideApprovalInput"] {
  return { verdict, note: note.trim() || undefined, revision: approval.subject_revision }
}

/**
 * Decides one approval. A decision moves documents, tasks, the brief and the
 * inbox as well, so everything on screen is read again, after a refusal too:
 * a 409 means the approval changed under the viewer. That one is also a
 * toast, since the row it was refused on may have left the list.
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
    onError: (error) => {
      if (error instanceof HttpError && error.status === 409) toast.error(error.message)
    },
    onSettled: () => queryClient.invalidateQueries(),
  })
}

/** Writes the note on an open impact review: what the upstream change means here. `revision` is the change the writer read about. */
export function useNoteApproval(id: string, revision?: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (note: string) => {
      const { data, error, response } = await api.POST("/api/v1/approvals/{id}/note", { params: { path: { id } }, body: { note, revision } })
      if (error) throw failure(error, response)
      return data
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: ["approvals"] }),
  })
}
