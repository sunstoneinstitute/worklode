import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { failure } from "./queries"

// Under "tasks" and "docs", so whatever changes a task or a document refreshes these too
const tasksKey = (project: string) => ["tasks", "deleted", project] as const
const docsKey = (project: string) => ["docs", "deleted", project] as const

/** A project's deleted tasks, each with who deleted it, when and why (WL-REQ-117) */
export function useDeletedTasks(project: string) {
  return useQuery({
    queryKey: tasksKey(project),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/tasks", { params: { query: { project, deleted: true } } })
      if (error) throw failure(error, response)
      return data.tasks ?? []
    },
  })
}

/** A project's deleted documents. A deleted one keeps its number and slug, which a live one may have taken since. */
export function useDeletedDocs(project: string) {
  return useQuery({
    queryKey: docsKey(project),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/docs", { params: { query: { project, deleted: true } } })
      if (error) throw failure(error, response)
      return data.docs ?? []
    },
  })
}

/** Restores one task. After it the task is back in every task list. A refusal reads the lists again too: someone else may have restored it. */
export function useRestoreTask() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (id: string) => {
      const { error, response } = await api.POST("/api/v1/tasks/{id}/undelete", { params: { path: { id } } })
      if (error) throw failure(error, response)
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: ["tasks"] }),
  })
}

/** useRestoreTask for a document */
export function useRestoreDoc() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (id: number) => {
      const { error, response } = await api.POST("/api/v1/docs/{id}/undelete", { params: { path: { id: String(id) } } })
      if (error) throw failure(error, response)
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: ["docs"] }),
  })
}
