import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { failure, readAgain } from "./queries"
import type { components } from "./schema"

export type Decision = components["schemas"]["ProjectDecision"]
export type DecisionAnswer = components["schemas"]["DecisionAnswer"]

/** Every question a project's tasks pose: the open ones first, then the answered ones, the latest first */
export function useProjectDecisions(project: string) {
  return useQuery({
    queryKey: ["decisions", project],
    // An answer is to the question as it was read, so that does not change under its reader
    refetchOnWindowFocus: false,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/decisions", { params: { path: { id: project } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/**
 * Answers one question, as the page shows it. The answer may assign and close
 * its task, so everything on screen is read again, after a refusal too: a 409
 * means the question or its task changed under the viewer.
 */
export function useAnswerDecision() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async ({ decision, answer }: { decision: Decision; answer: DecisionAnswer }) => {
      const { data, error, response } = await api.POST("/api/v1/tasks/{id}/decisions/{key}/decide", {
        params: { path: { id: decision.task ?? "", key: decision.key ?? "" } },
        body: { ...answer, sha256: decision.sha256 },
      })
      if (error) throw failure(error, response)
      return data
    },
    onSettled: (_, error) => readAgain(queryClient, error),
  })
}
