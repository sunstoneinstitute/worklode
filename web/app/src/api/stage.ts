import { queryOptions, useQueries, useQuery } from "@tanstack/react-query"
import { api } from "./client"
import { decideApproval, useAct } from "./intake"
import { failure, olderVersionOf, queryKeys, useMe, useProject, useProjectCrew } from "./queries"
import type { components } from "./schema"
import { isInvestigation } from "@/lib/signoffs"

// An investigation's stages, and its deliverables' versions, sign-offs and
// publish state (WL-REQ-1602, WL-REQ-1608).

type Schemas = components["schemas"]

export const stageKeys = {
  stage: (project: string) => [...queryKeys.projects.all, "stage", project] as const,
  versions: (deliverable: string, version: string) => ["deliverables", "versions", deliverable, version] as const,
  gate: (deliverable: string, version: string) => ["deliverables", "gate", deliverable, version] as const,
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

/** A closed project changes no more: nothing on it is offered that would be refused. False until it is known. */
export function useProjectClosed(project: string) {
  const staged = isInvestigation(useProject(project).data)
  return !!useProjectStage(project, staged).data?.closed_at
}

/**
 * Whether the viewer may change what a project plans to deliver: its
 * milestones, deliverables and the states reported by hand. An investigation
 * leaves that to its Crew and to administrators, until it is closed; any other
 * project to everybody. An investigation is `locked` until it is known, and
 * then says `why`. What cannot be read locks nothing: the server decides.
 */
export function usePlanLock(id: string): { locked: boolean; why?: "closed" | "crew" } {
  const me = useMe()
  const project = useProject(id)
  const staged = isInvestigation(project.data)
  const stage = useProjectStage(id, staged)
  const crew = useProjectCrew(id)
  if (stage.data?.closed_at) return { locked: true, why: "closed" }
  if (staged && (stage.isPending || crew.isPending)) return { locked: true }
  if (!staged || !me.id || me.admin || !crew.data || crew.data.some((m) => m.actor === me.id)) return { locked: false }
  return { locked: true, why: "crew" }
}

/**
 * Every version of a deliverable, read again whenever `version`, one the page
 * has to show, is new to it. A version never changes, so what was read stays true.
 */
const versionsQuery = (deliverable: string, version: string) =>
  queryOptions({
    queryKey: stageKeys.versions(deliverable, version),
    enabled: deliverable !== "" && version !== "",
    placeholderData: olderVersionOf(deliverable),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/deliverables/{id}/versions", { params: { path: { id: deliverable } } })
      if (error) throw failure(error, response)
      return data.versions ?? []
    },
  })

/** Every version of a deliverable, newest first, once `version` is among them; older ones while it loads */
export function useDeliverableVersions(deliverable: string, version: string) {
  return useQuery(versionsQuery(deliverable, version))
}

/** Who submitted the current version of each deliverable; undefined while unknown */
export function useSubmitters(gates: Schemas["PublishGate"][]): (string | undefined)[] {
  return useQueries({ queries: gates.map((g) => versionsQuery(g.deliverable ?? "", g.version ?? "")) }).map((q, i) => q.data?.find((v) => v.revision === gates[i].version)?.created_by)
}

/** The sign-offs one version had */
export function useVersionGate(deliverable: string, version: string) {
  return useQuery({
    queryKey: stageKeys.gate(deliverable, version),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/deliverables/{id}/publish-gate", {
        params: { path: { id: deliverable }, query: { version } },
      })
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

export function useSubmitVersion(deliverable: string) {
  return useAct(async (body: Schemas["SubmitVersionInput"]) => {
    const { data, error, response } = await api.POST("/api/v1/deliverables/{id}/versions", { params: { path: { id: deliverable } }, body })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

/** Says that `version` is live now */
export function useReportPublished(deliverable: string) {
  return useAct(async (version: string) => {
    const { data, error, response } = await api.POST("/api/v1/deliverables/{id}/report", {
      params: { path: { id: deliverable } },
      body: { state: "published", note: "", version },
    })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

export function useDecideVersion() {
  return useAct(decideApproval, REFRESH)
}

/** What an upstream change means for the deliverable, for whoever has to answer the question. `revision` and `note_sha256` say what the writer read (useNoteApproval). */
export function useExplainImpact() {
  return useAct(async ({ id, ...body }: Schemas["ApprovalNoteInput"] & { id: number }) => {
    const { data, error, response } = await api.POST("/api/v1/approvals/{id}/note", { params: { path: { id: String(id) } }, body })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}
