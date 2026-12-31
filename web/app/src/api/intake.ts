import { type UseMutationResult, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { type FreeFocus, watchFocus } from "@/lib/focus"
import { api } from "./client"
import { HttpError, failure, isUnanswered, queryKeys, readAgain } from "./queries"
import type { components } from "./schema"

// Intake (WL-REQ-1609): a shared idea's way through Selection and Editorial
// Evaluation. `task` is the idea's intake task, which names the candidate.

type Schemas = components["schemas"]
type Decide = Schemas["DecideApprovalInput"]

// Under "ideas", so an edited pitch refreshes the dossier that shows it
export const intakeKeys = {
  running: [...queryKeys.ideas.all, "intake"] as const,
  ended: [...queryKeys.ideas.all, "intake-ended"] as const,
  detail: (task: string) => [...queryKeys.ideas.all, "intake", task] as const,
}

/** The shared ideas that wait for something, or with `ended` those that became projects or were stopped */
export function useIntake({ ended = false, enabled = true } = {}) {
  return useQuery({
    queryKey: ended ? intakeKeys.ended : intakeKeys.running,
    enabled,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/intake", { params: { query: ended ? { ended } : {} } })
      if (error) throw failure(error, response)
      return data.candidates ?? []
    },
  })
}

/** One idea's dossier. `task` is empty while the idea is private: then nothing is asked. */
export function useCandidate(task: string) {
  return useQuery({
    queryKey: intakeKeys.detail(task),
    enabled: task !== "",
    // Someone else may be changing what this person is about to decide on
    staleTime: 0,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/intake/{id}", { params: { path: { id: task } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/**
 * A write that resolves, or fails, only after the pages it changes have been
 * read again: a refusal then shows beside what the server now says. Without a
 * clear answer everything on screen has been read by then (`lookAgain`), so
 * nothing waits for these pages a second time.
 */
export function useAct<V, R>(write: (vars: V) => Promise<R>, refresh: readonly (readonly unknown[])[]) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: write,
    onSettled: (_data, error) => {
      const read = readAgain(queryClient, error, refresh)
      if (!error || !isUnanswered(error)) return read
    },
  })
}

/**
 * Takes an act, then runs `done`, which moves the focus to the new state, once
 * the page shows that state. The act often takes its own form off the page, and
 * mutate's onSuccess does not run after that. A refusal that does so (somebody
 * else was faster) is for the KeepRefusals around the act.
 *
 * The next step can be on screen well before the rest of the page is read. So
 * `done` gets `free`, which says at the moment of the move whether the reader
 * has gone on to something else by then (`watchFocus`).
 */
export async function perform<R, V>(act: UseMutationResult<R, Error, V>, vars: V, done: (free: FreeFocus) => void) {
  const free = watchFocus()
  await act.mutateAsync(vars)
  requestAnimationFrame(() => done(free))
}

const REFRESH = [queryKeys.ideas.all, queryKeys.projects.all, queryKeys.tasks.all]

/** Gives the idea to a person: adopting it, or handing it over */
export function useAdopt() {
  return useAct(async ({ task, assignee }: { task: string; assignee: string }) => {
    const { data, error, response } = await api.POST("/api/v1/tasks/{id}/assign", { params: { path: { id: task } }, body: { assignee } })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

export function useStartSelection(task: string) {
  return useAct(async () => {
    const { data, error, response } = await api.POST("/api/v1/intake/{id}/selection", { params: { path: { id: task } } })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

export function useAddLitmusTest(ideaId: string) {
  return useAct(async (body: Schemas["CreateLitmusTestInput"]) => {
    const { data, error, response } = await api.POST("/api/v1/ideas/{id}/litmus-tests", { params: { path: { id: ideaId } }, body })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

export function useAnswerGate1(task: string) {
  return useAct(async (body: Schemas["Gate1Input"]) => {
    const { data, error, response } = await api.POST("/api/v1/intake/{id}/gate1", { params: { path: { id: task } }, body })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

/** Replaces the idea's pre-research with this list */
export function useSavePreResearch(ideaId: string) {
  return useAct(async (body: Schemas["PutPreResearchInput"]) => {
    const { data, error, response } = await api.PUT("/api/v1/ideas/{id}/pre-research", { params: { path: { id: ideaId } }, body })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

/** Adds a source to a shared idea, which makes a new version of its dossier; the server sets its category */
export function useAddIdeaSource(ideaId: string) {
  return useAct(
    async (body: Schemas["CreateProjectDocumentInput"]) => {
      const { data, error, response } = await api.POST("/api/v1/ideas/{id}/sources", { params: { path: { id: ideaId } }, body })
      if (error) throw failure(error, response)
      return data
    },
    [...REFRESH, queryKeys.documents.all],
  )
}

export function useAnswerGate2(task: string) {
  return useAct(async (body: Schemas["Gate2Input"]) => {
    const { data, error, response } = await api.POST("/api/v1/intake/{id}/gate2", { params: { path: { id: task } }, body })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

export function useChangeProposal(task: string) {
  return useAct(async (body: Schemas["LaunchProposal"]) => {
    const { data, error, response } = await api.PUT("/api/v1/intake/{id}/proposal", { params: { path: { id: task } }, body })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

/** What happens to an idea that Editorial Evaluation sent back: another round of Selection, a pause or the end. The last two take a reason. */
export function useMoveIdea(task: string) {
  const params = { path: { id: task } }
  return useAct(async ({ move, reason }: { move: "selection" | "park" | "close"; reason: string }) => {
    const { data, error, response } =
      move === "selection"
        ? await api.POST("/api/v1/intake/{id}/selection", { params })
        : await api.POST(move === "park" ? "/api/v1/intake/{id}/park" : "/api/v1/intake/{id}/close", { params, body: { reason } })
    if (error) throw failure(error, response)
    return data
  }, REFRESH)
}

/** Sends one decision. `revision` is the version that was on screen. */
export async function decideApproval({ id, ...body }: Decide & { id: number }) {
  const { data, error, response } = await api.POST("/api/v1/approvals/{id}/decide", { params: { path: { id: String(id) } }, body })
  if (error) throw failure(error, response)
  return data
}

export function useDecideDossier() {
  return useAct(decideApproval, REFRESH)
}

/** The refusal's messages by field, for a form whose fields are named like the server's */
export function serverErrors(error: Error | null): Record<string, string> {
  return (error instanceof HttpError && error.fields) || {}
}
