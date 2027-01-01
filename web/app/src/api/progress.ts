import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { type QueryClient, queryOptions, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "./client"
import { HttpError, failure, isSignedOut, isUnanswered, lookAgain, queryKeys, readAgain } from "./queries"
import { markStale } from "./query-client"
import { pageSession } from "./session"
import type { components } from "./schema"

export type ProjectProgress = components["schemas"]["ProjectProgress"]
export type ProgressSpec = components["schemas"]["ProgressSpec"]
export type ProgressPlan = components["schemas"]["ProgressPlan"]
export type ProgressTask = components["schemas"]["ProgressTask"]
export type ProgressMerge = components["schemas"]["ProgressMerge"]
export type ProgressOffer = components["schemas"]["ProgressOffer"]
export type ProgressSlice = components["schemas"]["ProgressSlice"]
export type RallyBand = components["schemas"]["RallyBand"]
export type ProgressGroup = components["schemas"]["ProgressGroup"]
export type ProgressUserStory = components["schemas"]["ProgressUserStory"]
type ProgressSummary = components["schemas"]["ProgressSummary"]
type ProgressEventFrame = components["schemas"]["ProgressEventFrame"]

/** What the page's rows are (WL-REQ-1844) */
export type ProgressBy = "spec" | "userstory"

/** A group's rows. A user story's holds what a spec's does, but the document behind it and its buttons. */
export const progressRows = (group: ProgressGroup): ProgressSpec[] => group.specs ?? group.user_stories ?? []

/** What tells a row from the others: its reference. The one row for requirements outside every user story has none. */
export const rowId = (row: ProgressSpec) => row.ref || row.group || ""

export const progressKey = (project: string, by: ProgressBy = "spec") => ["projects", "progress", project, by] as const

async function readProgress(project: string, by: ProgressBy) {
  const { data, error, response } = await api.GET("/api/v1/projects/{id}/progress", { params: { path: { id: project }, query: { by } } })
  if (error) throw failure(error, response)
  return data
}

const progressQuery = (project: string, by: ProgressBy) =>
  queryOptions({
    queryKey: progressKey(project, by),
    queryFn: () => readProgress(project, by),
    // The other view's rows stay until these are here, so switching moves nothing above them
    placeholderData: (old, query) => (query?.queryKey[2] === project ? old : undefined),
    // The live feed keeps it current, one row at a time
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })

/** A project's Progress page. `useProgressLive` keeps it current. */
export function useProgress(project: string, by: ProgressBy) {
  return useQuery(progressQuery(project, by))
}

/** Puts one spec's fresh row in place. A spec that changed group, or is new, goes to the end of its group; `row` null drops it. */
export function withSpec(data: ProjectProgress, doc: number, row: ProgressSpec | null): ProjectProgress {
  let placed = row === null
  const groups = (data.groups ?? []).map((group) => {
    const specs = group.specs ?? []
    if (!specs.some((spec) => spec.doc === doc)) return group
    if (row === null || group.key !== row.group) return { ...group, specs: specs.filter((spec) => spec.doc !== doc) }
    placed = true
    return { ...group, specs: specs.map((spec) => (spec.doc === doc ? row : spec)) }
  })
  if (placed || row === null) return { ...data, groups }
  return { ...data, groups: groups.map((group) => (group.key === row.group ? { ...group, specs: [...(group.specs ?? []), row] } : group)) }
}

function withSummary(data: ProjectProgress, { rally, draft, counts, bar }: ProgressSummary): ProjectProgress {
  return { ...data, rally, draft, counts, bar }
}

// --- the live feed (WL-REQ-1339, WL-REQ-1787) -------------------------------

/** Frames that arrive together refresh the page once */
const COALESCE_MS = 150
/** The shortest time between two refreshes, so a busy project costs one a second */
const SPACING_MS = 1_000
/** More changed rows than this are cheaper read as one whole page */
const MAX_ROWS = 8
/** A tab hidden this long lets its connection go; coming back catches it up */
const HIDDEN_MS = 30_000
const MAX_BACKOFF_MS = 60_000

export type FeedStatus = "live" | "reconnecting" | "signed-out"

/** How often each spec (by doc id) and task (by id) has changed since the page opened */
export type Touches = Readonly<Record<string, number>>

/**
 * Follows a project's events and re-reads what they name: the summary on
 * every frame, and each spec's row. By user story it re-reads the whole page,
 * since no frame says which user stories it touches. A dropped connection, or a tab that was
 * hidden for a while, is caught up with one whole read, whose `event_cursor`
 * is where the new connection starts, so nothing is missed in between. The same
 * happens after a session that ended, once there is one again.
 */
function followProgress(
  queryClient: QueryClient,
  project: string,
  by: ProgressBy,
  { onStatus, onTouch }: { onStatus: (status: FeedStatus) => void; onTouch: (keys: string[]) => void },
) {
  const queryKey = progressKey(project, by)
  const path = { id: project }
  let source: EventSource | undefined
  let openedAt = 0
  let stopped = false
  let signedOut = false
  // Reads that failed, and connections that dropped, in a row: each waits longer
  let failures = 0
  let drops = 0
  let busy = false
  let lastRead = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  let hiding: ReturnType<typeof setTimeout> | undefined
  // What the next refresh has to read
  let whole = false
  let summary = false
  let specs = new Set<number>()
  let touched = new Set<string>()

  function schedule() {
    if (stopped || signedOut || busy || timer !== undefined || document.hidden || !(whole || summary)) return
    const tries = Math.max(failures, source ? 0 : drops)
    const wait = tries > 0 ? Math.min(SPACING_MS * 2 ** (tries - 1), MAX_BACKOFF_MS) * (1 + Math.random() / 4) : COALESCE_MS
    timer = setTimeout(() => {
      timer = undefined
      void refresh()
    }, Math.max(wait, lastRead + SPACING_MS - Date.now()))
  }

  async function refresh() {
    const want = { whole: whole || specs.size > MAX_ROWS, specs, touched }
    whole = summary = false
    specs = new Set()
    touched = new Set()
    busy = true
    try {
      if (want.whole) await readWhole()
      else await readRows([...want.specs])
      if (stopped) return
      failures = 0
      onTouch([...want.touched])
      if (!source) connect(queryClient.getQueryData<ProjectProgress>(queryKey)?.event_cursor ?? 0)
    } catch (error) {
      if (stopped) return
      if (error instanceof HttpError && (error.status === 403 || error.status === 404)) {
        // The project is gone, or no longer this reader's: the layout says so
        // once it has nothing older to show
        close()
        void queryClient.resetQueries({ queryKey: queryKeys.projects.detail(project) })
        return
      }
      if (isSignedOut(error)) {
        signedOut = true
        disconnect()
        onStatus("signed-out")
      } else if (!source) onStatus("reconnecting")
      failures++
      whole ||= want.whole
      summary = true
      for (const doc of want.specs) specs.add(doc)
      for (const key of want.touched) touched.add(key)
    } finally {
      busy = false
      lastRead = Date.now()
      onSession()
      schedule()
    }
  }

  /** Goes on where it stopped, once the session that had ended works again */
  function onSession() {
    if (stopped || !signedOut || pageSession.refusals() > 0) return
    signedOut = false
    onStatus("reconnecting")
    catchUp()
  }

  async function readWhole() {
    queryClient.setQueryData(queryKey, await readProgress(project, by))
  }

  async function readRows(docs: number[]) {
    const [head, ...rows] = await Promise.all([
      api.GET("/api/v1/projects/{id}/progress/summary", { params: { path } }),
      ...docs.map(async (doc) => {
        const { data, error, response } = await api.GET("/api/v1/projects/{id}/progress/spec/{doc}", { params: { path: { ...path, doc: String(doc) } } })
        if (response.status === 404) return { doc, row: null }
        if (error) throw failure(error, response)
        return { doc, row: data }
      }),
    ])
    if (head.error) throw failure(head.error, head.response)
    queryClient.setQueryData<ProjectProgress>(queryKey, (old) => old && rows.reduce((data, { doc, row }) => withSpec(data, doc, row), withSummary(old, head.data)))
  }

  function connect(after: number) {
    const opened = new EventSource(`/api/v1/projects/${encodeURIComponent(project)}/progress/events?after=${after}`)
    source = opened
    opened.addEventListener("progress", (event: MessageEvent<string>) => {
      const frame = JSON.parse(event.data) as ProgressEventFrame
      for (const doc of frame.specs ?? []) {
        specs.add(doc)
        touched.add(String(doc))
      }
      // A frame names the specs the plan covers now; one it stopped covering still shows it
      if (frame.plan) for (const doc of specsShowing(frame.plan)) specs.add(doc)
      if (frame.task) touched.add(frame.task)
      changed()
    })
    opened.onopen = () => {
      openedAt = Date.now()
      onStatus("live")
    }
    opened.onerror = () => {
      disconnect()
      drops = openedAt && Date.now() - openedAt > 10 * SPACING_MS ? 1 : drops + 1
      openedAt = 0
      onStatus("reconnecting")
      catchUp()
    }
  }

  function changed() {
    if (by === "userstory") whole = true
    summary = true
    schedule()
  }

  function specsShowing(plan: number) {
    const groups = queryClient.getQueryData<ProjectProgress>(queryKey)?.groups ?? []
    return groups.flatMap((group) => group.specs ?? []).flatMap(({ doc, plans }) => (doc && plans?.some((shown) => shown.doc === plan) ? [doc] : []))
  }

  function disconnect() {
    source?.close()
    source = undefined
  }

  /** Reads the whole page again, which reconnects when there is no connection */
  function catchUp() {
    whole = true
    clearTimeout(timer)
    timer = undefined
    schedule()
  }

  function onVisibility() {
    clearTimeout(hiding)
    if (document.hidden) hiding = setTimeout(disconnect, HIDDEN_MS)
    else if (!source) {
      failures = drops = 0
      catchUp()
    } else schedule()
  }

  function close() {
    stopped = true
    clearTimeout(timer)
    clearTimeout(hiding)
    disconnect()
    document.removeEventListener("visibilitychange", onVisibility)
    unsubscribe()
  }

  document.addEventListener("visibilitychange", onVisibility)
  const unsubscribe = pageSession.subscribe(onSession)
  if (document.hidden) onVisibility()
  connect(queryClient.getQueryData<ProjectProgress>(queryKey)?.event_cursor ?? 0)
  return {
    close,
    /** Re-reads one spec's row, or only the summary, after a write from this page */
    refresh(doc?: number) {
      if (doc !== undefined) specs.add(doc)
      changed()
    },
  }
}

/**
 * Keeps a loaded Progress page current. `ready` is false until the first read
 * is in the cache.
 */
export function useProgressLive(project: string, by: ProgressBy, ready: boolean) {
  const queryClient = useQueryClient()
  const [status, setStatus] = useState<FeedStatus>("live")
  const [touches, setTouches] = useState<Touches>({})
  const feed = useRef<ReturnType<typeof followProgress>>(undefined)

  useEffect(() => {
    if (!ready) return
    const opened = followProgress(queryClient, project, by, {
      onStatus: setStatus,
      onTouch: (keys) => {
        if (keys.length > 0) setTouches((old) => ({ ...old, ...Object.fromEntries(keys.map((key) => [key, (old[key] ?? 0) + 1])) }))
      },
    })
    feed.current = opened
    return () => {
      feed.current = undefined
      opened.close()
    }
  }, [queryClient, project, by, ready])

  const refresh = useCallback((doc?: number) => feed.current?.refresh(doc), [])
  return { status, touches, refresh }
}

// --- the acts (WL-REQ-1783) --------------------------------------------------

/**
 * The page's writes. Each resolves with the server's reply and throws an
 * `HttpError` carrying its reason. None applies its own result: the row is
 * read again (WL-REQ-1337).
 */
export function useProgressActs(project: string, refresh: (doc?: number) => void) {
  const queryClient = useQueryClient()
  return useMemo(() => {
    const params = { path: { id: project } }
    async function sent<T>(call: Promise<{ data?: T; error?: object; response: Response }>, doc?: number) {
      try {
        const { data, error, response } = await call
        if (error) throw failure(error, response)
        return data as T
      } catch (error) {
        if (isUnanswered(error)) await lookAgain(queryClient, error as Error)
        else if (error instanceof HttpError && error.changed) await readAgain(queryClient, error, [["projects", "progress", project]])
        throw error
      } finally {
        // A refusal means the page was out of date, so it is read again either way
        refresh(doc)
        // The document, the task lists and the reviews show it too
        void markStale(queryClient)
      }
    }
    return {
      /** `read` is the offer the reader saw, which says what they accept (WL-REQ-1925) */
      accept: (spec: number, doc: number, read?: ProgressOffer) =>
        sent(api.POST("/api/v1/projects/{id}/progress/accept", { params, body: { doc, version: read?.version, sha256: read?.sha256 } }), spec),
      plan: (doc: number) => sent(api.POST("/api/v1/projects/{id}/progress/plan", { params, body: { doc } }), doc),
      rally: (doc: number) => sent(api.POST("/api/v1/projects/{id}/progress/rally/add", { params, body: { doc } }), doc),
      review: (spec: number, doc: number) => sent(api.POST("/api/v1/reviews", { body: { doc } }), spec),
      merge: (spec: number, task: string, { repo, number }: ProgressMerge) =>
        sent(api.POST("/api/v1/projects/{id}/progress/merge", { params, body: { task, pr: { repo, number } } }), spec),
      confirm: () => sent(api.POST("/api/v1/projects/{id}/progress/rally/confirm", { params })),
      discard: () => sent(api.POST("/api/v1/projects/{id}/progress/rally/discard", { params })),
    }
  }, [project, refresh, queryClient])
}

export type ProgressActs = ReturnType<typeof useProgressActs>
