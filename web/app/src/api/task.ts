import { useEffect, useMemo, useState } from "react"
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { failure, queryKeys, readAgain } from "./queries"
import type { components } from "./schema"

// The task page's reads and its one write (WL-REQ-1755). The page's key starts
// with "tasks", so a write to a task refreshes its page and every task list.

type Schemas = components["schemas"]
export type TaskPage = Schemas["TaskPage"]
export type TaskLink = Schemas["TaskLink"]
export type TaskPrerequisites = Schemas["TaskPrerequisites"]
export type PrerequisiteNode = Schemas["PrerequisiteNode"]
export type ActivityRow = Schemas["TaskActivityRow"]

/** Everything a task's page shows, by its id or an id it had before */
export function useTaskPage(id: string) {
  return useQuery({
    queryKey: [...queryKeys.tasks.all, "page", id],
    // A reader publishes the draft they have read, so it does not change under them
    refetchOnWindowFocus: ({ state }) => state.data?.state !== "draft",
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/tasks/{id}/page", { params: { path: { id }, query: { as: "blocks", reading: true } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** Moves a draft task to ready, as the page shows it (WL-REQ-1925), and resolves once the page shows the result */
export function usePublishTask({ project = "", id, text_sha256 }: TaskPage) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async () => {
      const { data, error, response } = await api.POST("/api/v1/projects/{id}/tasks/publish", { params: { path: { id: project } }, body: { task: id, sha256: text_sha256 } })
      if (error) throw failure(error, response)
      return data
    },
    onSettled: (_, error) => readAgain(queryClient, error, [queryKeys.tasks.all]),
  })
}

export const ACTIVITY_PAGE = 200
const FLUSH_MS = 100
const RETRY_MS = 2_000
const MAX_RETRY_MS = 60_000

/**
 * A task's activity, newest first, followed live from the moment it is read
 * (WL-REQ-1237). The stream starts at the newest row the first page has, so
 * nothing falls between the two, and `showOlder` pages back to the start.
 */
export function useTaskActivity(id: string) {
  const log = useInfiniteQuery({
    // Not under "tasks": the stream keeps it current, so a write to a task
    // must not read it again
    queryKey: ["task-activity", id],
    staleTime: Infinity,
    initialPageParam: "",
    queryFn: async ({ pageParam }) => {
      const { data, error, response } = await api.GET("/api/v1/tasks/{id}/activity", {
        params: { path: { id }, query: { before: pageParam || undefined, limit: ACTIVITY_PAGE } },
      })
      if (error) throw failure(error, response)
      return data
    },
    getNextPageParam: (page) => page.next_before || undefined,
  })
  const [live, setLive] = useState<ActivityRow[]>([])
  const [shown, setShown] = useState(ACTIVITY_PAGE)
  const head = log.data ? (log.data.pages[0].activity?.[0]?.id ?? "0") : undefined

  useEffect(() => {
    if (head === undefined) return
    return followActivity(id, head, (rows) => setLive((old) => [...rows, ...old]))
  }, [id, head])

  // The log can be read again while the stream runs, and then has rows that the
  // stream brought. It has only its newest page again, so older live rows go
  // after it. Ids compare as text in the order of the log.
  const rows = useMemo(() => {
    const read = log.data?.pages.flatMap((page) => page.activity ?? []) ?? []
    const byId = new Map([...live, ...read].map((row) => [row.id ?? "", row]))
    return [...byId.values()].sort((a, b) => ((a.id ?? "") < (b.id ?? "") ? 1 : -1))
  }, [live, log.data])
  return {
    log,
    // An agent can write thousands of rows while a page is open. The oldest
    // on show give way to new ones and wait behind "Show older".
    rows: rows.slice(0, shown),
    hasOlder: rows.length > shown || log.hasNextPage,
    showOlder: () => {
      setShown(shown + ACTIVITY_PAGE)
      if (rows.length < shown + ACTIVITY_PAGE && log.hasNextPage) void log.fetchNextPage()
    },
  }
}

/**
 * Calls `onRows` with the rows written after `cursor`, newest first, each
 * once. The browser resumes a dropped connection from the last id it saw. It
 * gives up when the server answers an error, as one does while restarting, so
 * then a new connection starts where the last one stopped.
 */
function followActivity(id: string, cursor: string, onRows: (rows: ActivityRow[]) => void) {
  let source: EventSource
  let retry: ReturnType<typeof setTimeout> | undefined
  let flush: ReturnType<typeof setTimeout> | undefined
  let wait = RETRY_MS
  let batch: ActivityRow[] = []

  function connect() {
    source = new EventSource(`/api/v1/tasks/${encodeURIComponent(id)}/activity/events?after=${cursor}`)
    source.addEventListener("activity", (event: MessageEvent<string>) => {
      const row = JSON.parse(event.data) as ActivityRow
      if (row.id === undefined || row.id <= cursor) return
      cursor = row.id
      batch.unshift(row)
      // A burst is one update of the page, not one for each row
      flush ??= setTimeout(() => {
        flush = undefined
        onRows(batch)
        batch = []
      }, FLUSH_MS)
    })
    source.onopen = () => {
      wait = RETRY_MS
    }
    source.onerror = () => {
      if (source.readyState !== EventSource.CLOSED) return
      retry = setTimeout(connect, wait)
      wait = Math.min(wait * 2, MAX_RETRY_MS)
    }
  }

  connect()
  return () => {
    source.close()
    clearTimeout(retry)
    clearTimeout(flush)
  }
}
