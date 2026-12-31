import { useQuery } from "@tanstack/react-query"
import { api } from "./client"
import { useAct } from "./intake"
import { failure, fetchProjectCrew, projectCrewKey, queryKeys } from "./queries"
import type { components } from "./schema"

// Invitations, the two consents a lead handoff needs, and the Crew's history
// (WL-REQ-1605). Adding, removing and asking for a handoff are in mutations.ts.

export type CrewInvitation = components["schemas"]["CrewInvitation"]
export type CrewHistoryEntry = components["schemas"]["CrewHistoryEntry"]

// The lead decides who may move the project on, so its stage is read again too
const refreshes = (project: string) => [projectCrewKey(project), queryKeys.projects.all]

/** Everyone invited to a project's Crew, those who have not joined yet first. They come with its roster. */
export function useInvitations(project: string) {
  return useQuery({
    queryKey: projectCrewKey(project),
    queryFn: () => fetchProjectCrew(project),
    select: (roster) => roster.invitations ?? [],
  })
}

/** Every change to a project's Crew, newest first */
export function useCrewHistory(project: string) {
  return useQuery({
    queryKey: [...projectCrewKey(project), "history"],
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/crew-history", { params: { path: { id: project } } })
      if (error) throw failure(error, response)
      return data?.history ?? []
    },
  })
}

/** Everyone who was ever given a task in the project, most tasks first (WL-REQ-764) */
export function useContributors(project: string) {
  return useQuery({
    queryKey: [...projectCrewKey(project), "contributors"],
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/contributors", { params: { path: { id: project } } })
      if (error) throw failure(error, response)
      return data?.contributors ?? []
    },
  })
}

/** The viewer, who leads now or would lead next, agrees to the handoff they read */
export function useAcceptHandoff(project: string) {
  return useAct(async (handoff: number) => {
    const { data, error, response } = await api.POST("/api/v1/projects/{id}/lead-handoff/accept", { params: { path: { id: project } }, body: { handoff } })
    if (error) throw failure(error, response)
    return data
  }, refreshes(project))
}

/** The viewer, an Editor or Science Lead on the Crew, stands in for a lead who cannot answer */
export function useAuthorizeHandoff(project: string) {
  return useAct(async (handoff: number) => {
    const { data, error, response } = await api.POST("/api/v1/projects/{id}/lead-handoff/authorize", { params: { path: { id: project } }, body: { handoff } })
    if (error) throw failure(error, response)
    return data
  }, refreshes(project))
}

export function useInvite(project: string) {
  return useAct(async (body: { display_name: string; email: string; role: string }) => {
    const { data, error, response } = await api.POST("/api/v1/projects/{id}/invitations", { params: { path: { id: project } }, body })
    if (error) throw failure(error, response)
    return data
  }, refreshes(project))
}

/** Says which signed-in person an invitation was for; they join the Crew in the invited role */
export function useLinkInvitation(project: string) {
  return useAct(async ({ invitation, actor }: { invitation: number; actor: string }) => {
    const { data, error, response } = await api.POST("/api/v1/projects/{id}/invitations/{inv}/link", {
      params: { path: { id: project, inv: String(invitation) } },
      body: { actor },
    })
    if (error) throw failure(error, response)
    return data
  }, refreshes(project))
}

export function useWithdrawInvitation(project: string) {
  return useAct(async (invitation: number) => {
    const { error, response } = await api.DELETE("/api/v1/projects/{id}/invitations/{inv}", {
      params: { path: { id: project, inv: String(invitation) } },
    })
    if (error) throw failure(error, response)
  }, refreshes(project))
}
