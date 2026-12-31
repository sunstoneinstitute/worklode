import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { failure, isUnanswered, queryKeys, readAgain } from "./queries"
import type { components } from "./schema"

// Intake (WL-REQ-1609): a shared idea's way through Selection and Editorial
// Evaluation. `task` is the idea's intake task, which names the candidate.

type Schemas = components["schemas"]

// Under "ideas", so an edited pitch refreshes the dossier that shows it
export const intakeKeys = {
  detail: (task: string) => [...queryKeys.ideas.all, "intake", task] as const,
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

/** Adds a source to a shared idea, which makes a new version of its dossier; the server sets its category */
export function useAddIdeaSource(ideaId: string) {
  return useAct(
    async (body: Schemas["CreateProjectDocumentInput"]) => {
      const { data, error, response } = await api.POST("/api/v1/ideas/{id}/sources", { params: { path: { id: ideaId } }, body })
      if (error) throw failure(error, response)
      return data
    },
    [queryKeys.ideas.all, queryKeys.projects.all, queryKeys.tasks.all, queryKeys.documents.all],
  )
}
