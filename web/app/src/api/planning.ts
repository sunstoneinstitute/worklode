import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"
import type { components } from "./schema"

export type Deliverable = components["schemas"]["Deliverable"]
export type Milestone = components["schemas"]["Milestone"]

// Under "projects": a report or a new deliverable also changes a milestone's
// counts and what a project's own pages say, so a write refreshes all of them
const PROJECTS = ["projects"] as const
export const deliverablesKey = (project: string) => ["projects", "deliverables", project] as const
const milestonesKey = (project: string, children: boolean) => ["projects", "milestones", project, { children }] as const

/** A project's declared deliverables, and the states a person may report about one */
export function useDeliverables(project: string) {
  return useQuery({
    queryKey: deliverablesKey(project),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/deliverables", { params: { path: { id: project } } })
      if (error) throw failure(error, response)
      return { deliverables: data.deliverables ?? [], reportStates: data.report_states ?? [] }
    },
  })
}

/** A project's milestones in order. `children` also reads each one's tasks, deliverables and references. */
export function useMilestones(project: string, { children = false }: { children?: boolean } = {}) {
  return useQuery({
    queryKey: milestonesKey(project, children),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/milestones", {
        params: { path: { id: project }, query: children ? { children } : {} },
      })
      if (error) throw failure(error, response)
      return { milestones: data.milestones ?? [], reportStates: data.report_states ?? [] }
    },
  })
}

/**
 * Files the state a person says a deliverable is in (WL-REQ-118). `version` is
 * the one on screen: without it the server takes the newest, which the person
 * may not have seen. A refusal can mean that there is a newer one, so the page
 * is read again then too.
 */
export function useReportDeliverable() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async ({ id, state, version }: { id: string; state: string; version?: string }) => {
      const { error, response } = await api.POST("/api/v1/deliverables/{id}/report", { params: { path: { id } }, body: { state, note: "", ...(version ? { version } : {}) } })
      if (error) throw failure(error, response)
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: PROJECTS }),
  })
}

/** Declares that a milestone depends on a deliverable, in any project (WL-REQ-122) */
export function useAddReference() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async ({ milestone, deliverable }: { milestone: string; deliverable: string }) => {
      const { error, response } = await api.POST("/api/v1/references", {
        body: { from_kind: "milestone", from: milestone, to_kind: "deliverable", to: deliverable, rel: "depends_on" },
      })
      if (error) throw failure(error, response)
    },
    onSuccess: () => queryClient.invalidateQueries({ queryKey: PROJECTS }),
  })
}
