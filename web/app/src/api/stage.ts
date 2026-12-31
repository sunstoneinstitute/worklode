import { useQuery } from "@tanstack/react-query"
import { api } from "./client"
import { useAct } from "./intake"
import { failure, queryKeys } from "./queries"
import type { components } from "./schema"

// An investigation's stages (WL-REQ-1602).

type Schemas = components["schemas"]

const stageKeys = {
  stage: (project: string) => [...queryKeys.projects.all, "stage", project] as const,
}

/** Where a project stands, what its lead may confirm next, and each deliverable's publish gate */
export function useProjectStage(project: string, enabled = true) {
  return useQuery({
    queryKey: stageKeys.stage(project),
    enabled,
    // People sign off on what this shows, so it is read again on every visit
    staleTime: 0,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/stage", { params: { path: { id: project } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

const REFRESH = [queryKeys.projects.all, ["deliverables"], queryKeys.tasks.all, queryKeys.ideas.all]

export function useEnterStage(project: string) {
  return useAct(async (body: Schemas["EnterStageInput"]) => {
    const { data, error, response } = await api.POST("/api/v1/projects/{id}/stage", { params: { path: { id: project } }, body })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

export function useCloseProject(project: string) {
  return useAct(async (notes: string) => {
    const { data, error, response } = await api.POST("/api/v1/projects/{id}/close", { params: { path: { id: project } }, body: { notes } })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}
