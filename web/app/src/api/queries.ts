import { type QueryClient, type QueryKey, keepPreviousData, queryOptions, useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { asSentence } from "@/lib/sentence"
import { api, wordless } from "./client"
import { browser } from "./session"
import type { components } from "./schema"
import type { ErrorResponse } from "./types"

/** A non-2xx answer, carrying its status so the query client can decide on a retry. */
export class HttpError extends Error {
  status: number
  /** A 422's per-field messages, keyed by wire name (WL-REQ-1811) */
  fields?: Record<string, string>
  /** What someone changed after the page showed it, on a 409 that refuses to act on the new text (WL-REQ-1925) */
  changed?: string

  constructor(status: number, message: string, fields?: Record<string, string>, changed?: string) {
    super(message)
    this.name = "HttpError"
    this.status = status
    this.fields = fields
    this.changed = changed
  }
}

/** Nobody knows whether this write was recorded: its answer was lost, or was a server's error. Only a 4xx is the server's own no. */
export const isUnanswered = (error: unknown) => !(error instanceof HttpError && error.status < 500)

/** An unanswered write that a later read can still show to be recorded */
export class LostAnswer extends Error {
  /** Settles when one does, and never when none does */
  readonly recorded: Promise<void>
  /** Whether one has by now. It waits for a read that is under way, so that nobody says "it is not known" a moment before it is. */
  readonly isRecorded: () => Promise<boolean>
  constructor(error: Error, recorded: Promise<void>, isRecorded: () => Promise<boolean>) {
    super(error.message)
    this.recorded = recorded
    this.isRecorded = isRecorded
  }
}

/** Runs `then` when it turns out that the write behind `error` was recorded after all */
export function onceRecorded(error: unknown, then: () => void) {
  if (error instanceof LostAnswer) void error.recorded.then(then)
}

/** Waits for a write and runs `done` when it has gone through, also when that shows only after its answer was lost. It fails as the write does. */
export async function whenThrough(write: Promise<unknown>, done: () => void) {
  try {
    await write
  } catch (error) {
    onceRecorded(error, done)
    throw error
  }
  done()
}

/** The session had ended, so the server did nothing */
export const isSignedOut = (error: unknown) => error instanceof HttpError && error.status === 401

/** Thrown after starting the login redirect, so no error page renders meanwhile. A 4xx, so never retried. */
export class LoginRedirect extends HttpError {
  constructor() {
    super(401, "login required")
  }
}

// The store's names for a kind of refusal, which it puts around the reason:
// "project has no lead to hand off: invalid input"
const KIND = "(?:invalid input|invalid state transition|forbidden)"
const AROUND = new RegExp(`^${KIND}: |: ${KIND}$`, "g")

/** A body save's 409 carries a BodyConflict or BodyLock, not an ErrorResponse, so it has no words of its own */
export function failure(error: ErrorResponse | object, response: Response) {
  const e = error as ErrorResponse
  const reason = e.error?.replace(AROUND, "") || wordless(response.status)
  return new HttpError(response.status, reason, e.fields, e.changed)
}

/** Whether the server says that there is no such thing, or not any more */
export const isGone = (error: unknown) => error instanceof HttpError && error.status === 404

/** Reads what is on screen under `keys` again. Says whether all of it was read, some of it could not be, or some of it is gone. */
async function reread(queryClient: QueryClient, keys: readonly QueryKey[]) {
  await Promise.all(keys.map((queryKey) => queryClient.invalidateQueries({ queryKey })))
  const old = keys.flatMap((queryKey) => queryClient.getQueryCache().findAll({ queryKey, type: "active" })).filter(({ state }) => state.isInvalidated)
  return old.length === 0 ? "read" : old.every(({ state }) => isGone(state.error)) ? "gone" : "failed"
}

/**
 * Reads what is on screen under `keys` again, after a write that sent what the
 * page showed (WL-REQ-1925). A refusal of what changed since then also says
 * whether the page has the newest version now, and so does the answer. A page
 * whose own thing is gone says that itself, in place of a newest version.
 */
export async function readAgain(queryClient: QueryClient, error: Error | null, keys: readonly QueryKey[] = [[]]) {
  const now = { read: "The page now has the newest version.", failed: "The page could not load the newest version. Load the page again to see it.", gone: "" }[await reread(queryClient, keys)]
  if (error instanceof HttpError && error.changed) error.message = `${asSentence(error.message)} ${now}`.trim()
  return now
}

/** After a write that nobody knows the outcome of: reads everything on screen again, so the reader sees how things stand, and says so in the error */
export async function lookAgain(queryClient: QueryClient, error: Error) {
  const now = (await reread(queryClient, [[]])) !== "failed"
    ? "The page has been read again, so look there before you try again."
    : "The page could not be read again either, so it may show how things stood before."
  error.message = `${asSentence(error.message)} ${now}`
}

/**
 * Query keys follow the URL path, so everything under /api/v1/tasks is
 * `["tasks", ...]` and one invalidateQueries({ queryKey: ["tasks"] })
 * refreshes every task list, whatever its filter.
 */
export const queryKeys = {
  me: ["whoami"] as const,
  crew: ["crew"] as const,
  projects: {
    all: ["projects"] as const,
    list: ["projects"] as const,
    detail: (id: string) => ["projects", "detail", id] as const,
    crew: (id: string) => ["projects", "crew", id] as const,
    summary: (id: string) => ["projects", "summary", id] as const,
    setups: (id: string) => ["projects", "setups", id] as const,
    mergedTasks: (id: string, from: string, split?: string) => ["projects", "merged-tasks", id, from, split ?? null] as const,
  },
  tasks: {
    all: ["tasks"] as const,
    list: (project?: string, states?: string[]) =>
      ["tasks", { project: project ?? null, states: states ?? null }] as const,
  },
  documents: {
    all: ["documents"] as const,
    list: (project: string) => ["documents", { project }] as const,
    idea: (idea: string, version: string) => ["documents", "idea", idea, version] as const,
  },
  ideas: {
    all: ["ideas"] as const,
    list: ["ideas", "list"] as const,
    detail: (id: string) => ["ideas", "detail", id] as const,
    litmusTests: (id: string, version: string) => ["ideas", "litmus-tests", id, version] as const,
    preResearch: (id: string, version: string) => ["ideas", "pre-research", id, version] as const,
  },
  docs: (project: string, kind: string, closed: boolean) => ["docs", { project, kind, closed }] as const,
  rules: (project: string, closed: boolean) => ["rules", { project, closed }] as const,
}

export const meQueryOptions = queryOptions({
  queryKey: queryKeys.me,
  queryFn: async ({ client, queryKey }) => {
    const { data, error, response } = await api.GET("/api/v1/whoami")
    // Once a page is open it stays, with what was typed on it: SessionNotice offers the way to sign in
    if (response.status === 401 && client.getQueryData(queryKey) === undefined) {
      // WL-REQ-1308: no session sends the browser to log in and come back here
      browser.assign(`/auth/login?next=${encodeURIComponent(location.pathname + location.search)}`)
      throw new LoginRedirect()
    }
    if (error) throw failure(error, response)
    return data
  },
})

/** The signed-in actor. The root route's loader fetches it before any page renders. */
export function useMe() {
  return useSuspenseQuery(meQueryOptions).data
}

export function useProjects() {
  return useQuery({
    queryKey: queryKeys.projects.list,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects")
      if (error) throw failure(error, response)
      return data.projects ?? []
    },
  })
}

export function useProject(id: string) {
  return useQuery({
    queryKey: queryKeys.projects.detail(id),
    enabled: id !== "",
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}", { params: { path: { id } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

export function useCrew() {
  return useQuery({
    queryKey: queryKeys.crew,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/crew")
      if (error) throw failure(error, response)
      return data.crew ?? []
    },
  })
}

/** The people an x-options route answers: a model.CrewListResponse or model.ParticipantListResponse (WL-REQ-1887) */
export function useOptions(url: string | undefined) {
  return useQuery({
    queryKey: ["options", url],
    enabled: url !== undefined,
    queryFn: async () => {
      const { data, error, response } = await api.GET(url as "/api/v1/crew")
      if (error) throw failure(error, response)
      const { crew, participants } = data as components["schemas"]["CrewListResponse"] & components["schemas"]["ParticipantListResponse"]
      return (crew ?? participants ?? []).map((member) => ({
        id: member.actor ?? "",
        name: member.display_name || (member.actor ?? ""),
        roles: member.roles,
      }))
    },
  })
}

export const projectCrewKey = queryKeys.projects.crew

export async function fetchProjectCrew(id: string) {
  const { data, error, response } = await api.GET("/api/v1/projects/{id}/participants", {
    params: { path: { id } },
  })
  if (error) throw failure(error, response)
  return data
}

/** A project's Crew roster */
export function useProjectCrew(id: string) {
  return useQuery({
    queryKey: projectCrewKey(id),
    queryFn: () => fetchProjectCrew(id),
    select: (data) => data.participants ?? [],
  })
}

/** A project's pending lead handoff, or undefined when none is open (WL-REQ-1605) */
export function useLeadHandoff(id: string) {
  return useQuery({
    queryKey: projectCrewKey(id),
    queryFn: () => fetchProjectCrew(id),
    select: (data) => data.lead_handoff,
  })
}

/**
 * Tasks, optionally those of one project and in some states
 * (`GET /api/v1/tasks?project=&state=`). Bodies are left out (WL-REQ-1846).
 */
export function useTasks({ project, states }: { project?: string; states?: string[] } = {}) {
  return useQuery({
    queryKey: queryKeys.tasks.list(project, states),
    // A State filter change refetches; keep the old rows up meanwhile
    placeholderData: keepPreviousData,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/tasks", {
        params: { query: { project, state: states } },
      })
      if (error) throw failure(error, response)
      return data.tasks ?? []
    },
  })
}

/** What is late, what awaits review and each Crew member's load (WL-REQ-1797) */
export function useProjectSummary(id: string) {
  return useQuery({
    queryKey: queryKeys.projects.summary(id),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/summary", { params: { path: { id } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** The recommended agent setup per task kind, with the reason */
export function useProjectSetups(id: string) {
  return useQuery({
    queryKey: queryKeys.projects.setups(id),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/setups", { params: { path: { id } } })
      if (error) throw failure(error, response)
      return data.kinds ?? []
    },
  })
}

/** What each task merged since `from` cost and how well it held up; `split` divides the totals at that day */
export function useMergedTasks(id: string, from: string, split?: string) {
  return useQuery({
    queryKey: queryKeys.projects.mergedTasks(id, from, split),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/merged-tasks", {
        params: { path: { id }, query: { from, split } },
      })
      if (error) throw failure(error, response)
      return data
    },
    placeholderData: keepPreviousData,
  })
}

/** A project's documents register: its files, datasets and links (WL-REQ-1798) */
export function useProjectDocuments(id: string) {
  return useQuery({
    queryKey: queryKeys.documents.list(id),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/projects/{id}/documents", { params: { path: { id } } })
      if (error) throw failure(error, response)
      return data.documents ?? []
    },
  })
}

/** A project's backbone documents of one kind (WL-REQ-1805); `closed` adds withdrawn, superseded and executed ones */
export function useProjectDocs(id: string, kind: "spec" | "plan", closed: boolean) {
  return useQuery({
    queryKey: queryKeys.docs(id, kind, closed),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/docs", { params: { query: { project: id, kind, hide_terminal: !closed } } })
      if (error) throw failure(error, response)
      return data.docs ?? []
    },
  })
}

/** A project's rules (WL-REQ-1805); `closed` adds withdrawn and superseded ones */
export function useProjectRules(id: string, closed: boolean) {
  return useQuery({
    queryKey: queryKeys.rules(id, closed),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/rules", { params: { query: { project: id, hide_terminal: !closed } } })
      if (error) throw failure(error, response)
      return data ?? []
    },
  })
}

/** The caller's private ideas and every shared idea (WL-REQ-1799) */
export function useIdeas() {
  return useQuery({
    queryKey: queryKeys.ideas.list,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/ideas")
      if (error) throw failure(error, response)
      return data.ideas ?? []
    },
  })
}

/**
 * One idea, for its edit form. Never cached past the form, so the form opens
 * with a fresh read each time (WL-REQ-1810).
 */
export function useIdea(id: string) {
  return useQuery({
    queryKey: queryKeys.ideas.detail(id),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/ideas/{id}", { params: { path: { id } } })
      if (error) throw failure(error, response)
      return data
    },
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: false,
  })
}

/**
 * Keeps an older version of the same thing up while a newer one loads. Its
 * query has `isPlaceholderData` set meanwhile. The key ends in the thing's id
 * and its version.
 */
export const olderVersionOf =
  (id: string) =>
  <T>(data: T | undefined, before: { queryKey: readonly unknown[] } | undefined) =>
    before?.queryKey.at(-2) === id ? data : undefined

// What an approver reads beside the pitch (WL-REQ-1800). People sign off one
// version of the dossier, so each part is read for the version the page
// shows (IntakeCandidate.revision), and again when that moves on: a part read
// for a version is never older than it. `version` is undefined until it is
// known, and for a private idea, which has none of this: then nothing is asked.

/** A shared idea's litmus tests, newest first */
export function useLitmusTests(id: string, version: string | undefined) {
  return useQuery({
    queryKey: queryKeys.ideas.litmusTests(id, version ?? ""),
    enabled: version !== undefined,
    staleTime: 0,
    placeholderData: olderVersionOf(id),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/ideas/{id}/litmus-tests", { params: { path: { id } } })
      if (error) throw failure(error, response)
      return data.litmus_tests ?? []
    },
  })
}

/** A shared idea's latest pre-research, with its date and round; no findings when there is none */
export function usePreResearch(id: string, version: string | undefined) {
  return useQuery({
    queryKey: queryKeys.ideas.preResearch(id, version ?? ""),
    enabled: version !== undefined,
    staleTime: 0,
    placeholderData: olderVersionOf(id),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/ideas/{id}/pre-research", { params: { path: { id } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** A shared idea's sources, rows of the documents register (WL-REQ-1798) */
export function useIdeaSources(id: string, version: string | undefined) {
  return useQuery({
    queryKey: queryKeys.documents.idea(id, version ?? ""),
    enabled: version !== undefined,
    staleTime: 0,
    placeholderData: olderVersionOf(id),
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/ideas/{id}/sources", { params: { path: { id } } })
      if (error) throw failure(error, response)
      return data.documents ?? []
    },
  })
}

/**
 * What a body editor page edits (WL-REQ-1868): a document by ref, a rule
 * by ref (WL-REQ-12) or a task by id. `lockId` is what the lock routes
 * name it by: the doc id, the numeric rule id, the task id.
 */
export type BodyTarget = { kind: "doc"; ref: string } | { kind: "rule"; ref: string }

export type BodySubject = {
  lockId: string
  title: string
  /** A rule's heading, which its PUT replaces along with the body */
  heading: string
  /** The document kind ("spec", "plan"); "" for a rule */
  docKind: string
  blocks: components["schemas"]["EditorBlock"][]
  body_sha256: string
  /** The stored Markdown the blocks' offsets count into, and its version: what a thread anchors to */
  body: string
  version: number
  /** Where threads go (WL-REQ-1317) */
  threads: ThreadSubject
}

/**
 * A document or rule as thread subject. `openOn` is the document a new thread
 * is posted to: the document itself, or a document arranging the rule (none
 * when no document arranges it).
 */
export type ThreadSubject = { kind: "doc" | "rule"; id: number; ref: string; openOn?: number }
export type ReviewThread = components["schemas"]["ReviewThread"]

/** A task for its edit form with ?as=blocks, never from cache (WL-REQ-1810) */
export function useTaskRecord(ref: string) {
  return useQuery({
    queryKey: ["body", "task", ref],
    staleTime: 0,
    gcTime: 0,
    refetchOnWindowFocus: false,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/tasks/{id}", { params: { path: { id: ref }, query: { as: "blocks" } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** Reads the subject with ?as=blocks, never from cache: the hash must be the stored body's now */
export function useBodySubject(target: BodyTarget) {
  return useQuery({
    queryKey: ["body", target.kind, target.ref],
    staleTime: 0,
    gcTime: 0,
    queryFn: async (): Promise<BodySubject> => {
      const query = { as: "blocks" }
      if (target.kind === "rule") {
        const { data, error, response } = await api.GET("/api/v1/rules/{id}", { params: { path: { id: target.ref }, query } })
        if (error) throw failure(error, response)
        const heading = data.heading ?? ""
        const id = data.id ?? 0
        return {
          lockId: String(id), title: `${data.ref}: ${heading}`, heading, docKind: "", blocks: data.blocks ?? [], body_sha256: data.body_sha256 ?? "",
          body: data.body ?? "", version: data.version ?? 0,
          threads: { kind: "rule", id, ref: target.ref, openOn: data.arranged_in?.[0]?.doc },
        }
      }
      const resolved = await api.GET("/api/v1/docs/resolve", { params: { query: { ref: target.ref } } })
      if (resolved.error) throw failure(resolved.error, resolved.response)
      const id = resolved.data.id ?? 0
      const { data, error, response } = await api.GET("/api/v1/docs/{id}", { params: { path: { id: String(id) }, query } })
      if (error) throw failure(error, response)
      return {
        lockId: String(id), title: `${data.ref}: ${data.title}`, heading: "", docKind: data.kind ?? "", blocks: data.blocks ?? [], body_sha256: data.body_sha256 ?? "",
        body: data.body ?? "", version: data.version ?? 0,
        threads: { kind: "doc", id, ref: target.ref, openOn: id },
      }
    },
  })
}

/** A document's or rule's threads, bare notes and review threads together, `obsolete` included (WL-REQ-1323) */
export function useThreads(subject: ThreadSubject | undefined) {
  return useQuery({
    // Not the ref: a document without a number has none
    queryKey: ["threads", subject?.kind, subject?.id],
    enabled: subject !== undefined,
    queryFn: async (): Promise<ReviewThread[]> => {
      const s = subject!
      const { data, error, response } =
        s.kind === "doc"
          ? await api.GET("/api/v1/docs/{id}/threads", { params: { path: { id: String(s.id) } } })
          : await api.GET("/api/v1/rules/{id}/threads", { params: { path: { id: s.ref } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

export type Review = components["schemas"]["Review"]
export type ReviewGuide = components["schemas"]["ReviewGuide"]

/** One review with its threads, rounds and verdicts (WL-REQ-1775) */
export function useReview(id: string) {
  return useQuery({
    queryKey: ["reviews", "detail", id],
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/reviews/{id}", { params: { path: { id } } })
      if (error) throw failure(error, response)
      return data
    },
  })
}

/** The review's guide, with its skims only when `focused`; null when none was proposed (404) */
export function useReviewGuide(id: string, focused: boolean) {
  return useQuery({
    queryKey: ["reviews", "guide", id, focused],
    queryFn: async (): Promise<ReviewGuide | null> => {
      const { data, error, response } = await api.GET("/api/v1/reviews/{id}/guide", { params: { path: { id }, query: { focused } } })
      if (response.status === 404) return null
      if (error) throw failure(error, response)
      return data
    },
  })
}
