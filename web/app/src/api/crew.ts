import { useQuery } from "@tanstack/react-query"
import type { Client } from "openapi-fetch"
import { api } from "./client"
import { useAct } from "./intake"
import { failure, fetchProjectCrew, projectCrewKey, queryKeys } from "./queries"
import type { components } from "./schema"

// Invitations, the two consents a lead handoff needs, and the Crew's history
// (WL-REQ-1605). Adding, removing and asking for a handoff are in mutations.ts.
//
// TODO(WL-REQ-1605): the server routes are on their way, so the shapes are
// written out here. Once `make web-gen` has them in schema.d.ts, delete
// CrewInvitation, CrewHistoryEntry, CrewPaths and `crewApi`, and call `api`.

type LeadHandoff = components["schemas"]["LeadHandoff"]
type ErrorResponse = components["schemas"]["ErrorResponse"]

/** Someone who will join the Crew once they can sign in. `linked_actor` is who they turned out to be. */
export interface CrewInvitation {
  id: number
  display_name: string
  email?: string
  role: string
  invited_at: string
  invited_by?: string
  linked_actor?: string
  linked_at?: string | null
}

export interface CrewHistoryEntry {
  event: number
  at: string
  text: string
  by?: string
}

interface Answer<T> {
  200: { content: { "application/json": T } }
  default: { content: { "application/json": ErrorResponse } }
}
interface Write<Path, Body, T> {
  parameters: { path: Path }
  requestBody: { content: { "application/json": Body } }
  responses: Answer<T>
}
interface Act<Path, T> {
  parameters: { path: Path }
  responses: Answer<T>
}

interface CrewPaths {
  "/api/v1/projects/{id}/invitations": { post: Write<{ id: string }, { display_name: string; email: string; role: string }, CrewInvitation> }
  "/api/v1/projects/{id}/invitations/{inv}/link": { post: Write<{ id: string; inv: string }, { actor: string }, components["schemas"]["CrewMember"]> }
  "/api/v1/projects/{id}/invitations/{inv}": { delete: Act<{ id: string; inv: string }, undefined> }
  "/api/v1/projects/{id}/lead-handoff/accept": { post: Act<{ id: string }, LeadHandoff> }
  "/api/v1/projects/{id}/lead-handoff/authorize": { post: Act<{ id: string }, LeadHandoff> }
  "/api/v1/projects/{id}/crew-history": { get: Act<{ id: string }, { history: CrewHistoryEntry[] }> }
}

const crewApi = api as unknown as Client<CrewPaths>

// The lead decides who may move the project on, so its stage is read again too
const refreshes = (project: string) => [projectCrewKey(project), queryKeys.projects.all]

/** Everyone invited to a project's Crew, those who have not joined yet first. They come with its roster. */
export function useInvitations(project: string) {
  return useQuery({
    queryKey: projectCrewKey(project),
    queryFn: () => fetchProjectCrew(project),
    select: (roster) => (roster as { invitations?: CrewInvitation[] }).invitations ?? [],
  })
}

/** Every change to a project's Crew, newest first */
export function useCrewHistory(project: string) {
  return useQuery({
    queryKey: [...projectCrewKey(project), "history"],
    queryFn: async () => {
      const { data, error, response } = await crewApi.GET("/api/v1/projects/{id}/crew-history", { params: { path: { id: project } } })
      if (error) throw failure(error, response)
      return data?.history ?? []
    },
  })
}

/** The viewer, who leads now or would lead next, agrees to the pending handoff */
export function useAcceptHandoff(project: string) {
  return useAct(async () => {
    const { data, error, response } = await crewApi.POST("/api/v1/projects/{id}/lead-handoff/accept", { params: { path: { id: project } } })
    if (error) throw failure(error, response)
    return data
  }, refreshes(project))
}

/** The viewer, an Editor or Science Lead on the Crew, stands in for a lead who cannot answer */
export function useAuthorizeHandoff(project: string) {
  return useAct(async () => {
    const { data, error, response } = await crewApi.POST("/api/v1/projects/{id}/lead-handoff/authorize", { params: { path: { id: project } } })
    if (error) throw failure(error, response)
    return data
  }, refreshes(project))
}

export function useInvite(project: string) {
  return useAct(async (body: { display_name: string; email: string; role: string }) => {
    const { data, error, response } = await crewApi.POST("/api/v1/projects/{id}/invitations", { params: { path: { id: project } }, body })
    if (error) throw failure(error, response)
    return data
  }, refreshes(project))
}

/** Says which signed-in person an invitation was for; they join the Crew in the invited role */
export function useLinkInvitation(project: string) {
  return useAct(async ({ invitation, actor }: { invitation: number; actor: string }) => {
    const { data, error, response } = await crewApi.POST("/api/v1/projects/{id}/invitations/{inv}/link", {
      params: { path: { id: project, inv: String(invitation) } },
      body: { actor },
    })
    if (error) throw failure(error, response)
    return data
  }, refreshes(project))
}

export function useWithdrawInvitation(project: string) {
  return useAct(async (invitation: number) => {
    const { error, response } = await crewApi.DELETE("/api/v1/projects/{id}/invitations/{inv}", {
      params: { path: { id: project, inv: String(invitation) } },
    })
    if (error) throw failure(error, response)
  }, refreshes(project))
}
