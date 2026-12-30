import { useQuery } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"
import type { components } from "./schema"

export type ProjectCockpit = components["schemas"]["CockpitProjection"]
export type WorkItem = components["schemas"]["CockpitWorkItem"]

// Under "tasks", so whatever changes a task refreshes these facts too
const cockpitKey = (project: string) => ["tasks", "cockpit", project] as const

/**
 * What steers a project right now: its rally, focus, next decision, what
 * holds work up, who works on what, and its agent spend (WL-REQ-336).
 */
export function useProjectCockpit(project: string, { enabled = true }: { enabled?: boolean } = {}) {
  return useQuery({
    queryKey: cockpitKey(project),
    enabled,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/cockpit", { params: { path: { id: project } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** Every task being worked on or waiting to be: in progress, in review, ready, then blocked */
export function workItems({ work }: ProjectCockpit): WorkItem[] {
  return [work?.in_progress, work?.in_review, work?.ready, work?.blocked].flatMap((items) => items ?? [])
}
