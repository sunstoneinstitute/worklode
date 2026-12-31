import createClient, { type Middleware } from "openapi-fetch"
import { clearDrafts } from "@/hooks/use-draft"
import { asSentence } from "@/lib/sentence"
import type { paths } from "./schema"

const isWrite = (request: Request) => request.method !== "GET" && request.method !== "HEAD"

/** WL-REQ-1770: a session-authorized write carries the page header and a JSON body. */
const writeHeaders: Middleware = {
  onRequest({ request }) {
    if (isWrite(request)) {
      request.headers.set("X-Requested-With", "lode-web")
      if (!request.headers.has("Content-Type")) request.headers.set("Content-Type", "application/json")
    }
    return request
  },
}

let refused = 0
const watchers = new Set<() => void>()

/** How many answers since the last good one said that nobody is signed in. 0 while the session lasts. */
export const sessionRefusals = {
  count: () => refused,
  subscribe(watcher: () => void) {
    watchers.add(watcher)
    return () => void watchers.delete(watcher)
  },
}

/** Notices the end of the session. WL-REQ-1813: drafts can hold unpublished work, so they end with it. */
const watchSession: Middleware = {
  onResponse({ response }) {
    if (response.status === 401) {
      clearDrafts()
      refused++
    } else if (response.ok && refused > 0) refused = 0
    else return
    for (const watcher of watchers) watcher()
  },
}

/** What to tell a reader about an error the server gave no words for */
export function wordless(status: number) {
  if (status === 401) return "You are signed out. Load the page again to sign in."
  if (status === 403) return "You are not allowed to do this."
  if (status === 404) return "The server does not have this."
  if (status === 413) return "This is too large to send."
  if (status === 429) return "The server is busy. Try again in a moment."
  if (status >= 500) return `The server cannot answer now (error ${status}). Try again in a moment.`
  return `The server refused this without a reason (error ${status}).`
}

/** The words of an error answer from our own server */
const saidBy = (body: unknown) => (body && typeof body === "object" && "error" in body && typeof body.error === "string" ? body.error : "")

/**
 * What to tell a reader whose write got no 2xx, when the answer does not say it
 * itself. After an error of the server, or of a proxy before it, nobody knows
 * whether the write was recorded. Only a 4xx is a refusal.
 */
function aboutWrite(status: number, said: string) {
  if (status === 401) return "Your session has ended, so nothing was recorded."
  if (status < 500) return ""
  if (said && said !== "internal error") return `${asSentence(said)} It is not known whether this was recorded.`
  return `The server could not finish this (error ${status}), so it is not known whether it was recorded.`
}

/**
 * Gives an error answer without a JSON body, such as a proxy's while the server
 * restarts, a body like the server's own errors. openapi-fetch says there is no
 * `error` when that body is empty, so a write that failed would count as done
 * for every caller that asks `if (error)`.
 */
const nameEveryFailure: Middleware = {
  async onResponse({ request, response }) {
    const { status, statusText } = response
    if (status < 400) return
    const body: unknown = await response
      .clone()
      .json()
      .catch(() => undefined)
    const known = body && typeof body === "object" ? body : undefined
    const error = (isWrite(request) && aboutWrite(status, saidBy(body))) || (known ? "" : wordless(status))
    if (!error) return
    return new Response(JSON.stringify({ ...known, error }), { status, statusText, headers: { "Content-Type": "application/json" } })
  },
}

/** A request that got no answer. A browser's own words for it are "Failed to fetch". A request the page itself called off stays as it is. */
const nameNoAnswer: Middleware = {
  onError({ request, error }) {
    if (!(error instanceof TypeError)) return
    const words = isWrite(request)
      ? "The server did not answer, so it is not known whether this was recorded."
      : "The server did not answer. Check your connection and try again."
    return new Error(words, { cause: error })
  },
}

export const api = createClient<paths>({
  baseUrl: window.location.origin,
  credentials: "same-origin",
  // createClient captures its `fetch` option once, at module load, which in
  // tests runs before MSW's server.listen() has patched the global fetch.
  // This indirection reads globalThis.fetch at call time instead.
  fetch: (...args: Parameters<typeof fetch>) => globalThis.fetch(...args),
})
api.use(writeHeaders, watchSession, nameEveryFailure, nameNoAnswer)
