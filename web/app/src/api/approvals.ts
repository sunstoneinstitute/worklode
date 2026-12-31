import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { failure, readAgain } from "./queries"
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

/** Writes the note on an open impact review: what the upstream change means here */
export function useNoteApproval(id: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (note: string) => {
      const { data, error, response } = await api.POST("/api/v1/approvals/{id}/note", { params: { path: { id } }, body: { note } })
      if (error) throw failure(error, response)
      return data
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: ["approvals"] }),
  })
}
