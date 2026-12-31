import createClient, { type Middleware } from "openapi-fetch"
import { clearDrafts } from "@/hooks/use-draft"
import type { paths } from "./schema"

/** WL-REQ-1770: a session-authorized write carries the page header and a JSON body. */
const writeHeaders: Middleware = {
  onRequest({ request }) {
    if (request.method !== "GET" && request.method !== "HEAD") {
      request.headers.set("X-Requested-With", "lode-web")
      if (!request.headers.has("Content-Type")) request.headers.set("Content-Type", "application/json")
    }
    return request
  },
}

/** WL-REQ-1813: drafts can hold unpublished work, so they end with the session. */
const dropDraftsOn401: Middleware = {
  onResponse({ response }) {
    if (response.status === 401) clearDrafts()
    return response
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

/**
 * Gives an error answer without a JSON body, such as a proxy's while the server
 * restarts, a body like the server's own errors. openapi-fetch says there is no
 * `error` when that body is empty, so a write that failed would count as done
 * for every caller that asks `if (error)`.
 */
const nameEveryFailure: Middleware = {
  async onResponse({ response }) {
    if (response.status < 400) return
    const said: unknown = await response
      .clone()
      .json()
      .catch(() => undefined)
    if (said && typeof said === "object") return
    const { status, statusText } = response
    return new Response(JSON.stringify({ error: wordless(status) }), { status, statusText, headers: { "Content-Type": "application/json" } })
  },
}

/** A request that got no answer. A browser's own words for it are "Failed to fetch". A request the page itself called off stays as it is. */
const nameNoAnswer: Middleware = {
  onError({ error }) {
    if (error instanceof TypeError) return new Error("The server did not answer. Check your connection and try again.", { cause: error })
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
api.use(writeHeaders, dropDraftsOn401, nameEveryFailure, nameNoAnswer)
