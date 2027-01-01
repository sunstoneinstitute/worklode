import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { api } from "./client"
import { HttpError, failure } from "./queries"
import type { components } from "./schema"

export type Decision = components["schemas"]["ProjectDecision"]
export type DecisionAnswer = components["schemas"]["DecisionAnswer"]

/** Every question a project's tasks pose: the open ones first, then the answered ones, the latest first */
export function useProjectDecisions(project: string) {
  return useQuery({
    queryKey: ["decisions", project],
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/decisions", { params: { path: { id: project } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/**
 * Answers one question. The answer may assign and close its task, so
 * everything on screen is read again, after a refusal too: a 409 means the
 * question or its task changed under the viewer. That one is also a toast,
 * since the question may have left the list.
 */
export function useAnswerDecision() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async ({ decision, answer }: { decision: Decision; answer: DecisionAnswer }) => {
      const { data, error, response } = await api.POST("/api/v1/tasks/{id}/decisions/{key}/decide", {
        params: { path: { id: decision.task ?? "", key: decision.key ?? "" } },
        body: answer,
      })
      if (error) throw failure(error, response)
      return data
    },
    onError: (error) => {
      if (error instanceof HttpError && error.status === 409) toast.error(error.message)
    },
    onSettled: () => queryClient.invalidateQueries(),
  })
}
