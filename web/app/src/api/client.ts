import createClient, { type Middleware } from "openapi-fetch"
import { asSentence } from "@/lib/sentence"
import { pageSession } from "./session"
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

const WHOAMI = "/api/v1/whoami"
/**
 * The requests that whoever is signed in may make on this page: asking who that
 * is, and giving a body lock back. The lock's own session, which only this page
 * knows, guards the second, and the page sends it on its way out.
 */
const isForAnyone = (request: Request, schemaPath: string) =>
  schemaPath === WHOAMI || (request.method === "DELETE" && schemaPath === "/api/v1/locks/{kind}/{id}")
const numbers = new WeakMap<Request, number>()

/**
 * Ties every request to the person this page was loaded for, and notices the
 * end of their session. `X-Lode-Actor` names them, so the server refuses what
 * one person's page asks once somebody else is signed in in this browser, with
 * a 401: nothing they typed is recorded under the other's name.
 */
const watchSession: Middleware = {
  onRequest({ request, schemaPath }) {
    numbers.set(request, pageSession.sends())
    const reader = pageSession.reader()
    if (reader && !isForAnyone(request, schemaPath)) request.headers.set("X-Lode-Actor", encodeURIComponent(reader))
    return request
  },
  async onResponse({ request, response, schemaPath }) {
    const number = numbers.get(request) ?? 0
    if (response.status === 401) pageSession.refused(number, { asked: schemaPath === WHOAMI })
    if (!response.ok) return
    if (schemaPath === WHOAMI) {
      const said: unknown = await response.clone().json()
      const id = said && typeof said === "object" && "id" in said ? said.id : undefined
      // Not our server's answer: it always names somebody, "" on an instance without sign-in
      if (typeof id !== "string") return new Response(JSON.stringify({ error: wordless(502) }), { status: 502, headers: { "Content-Type": "application/json" } })
      // The page is being loaded again for somebody else: this answer never arrives on it
      if (!pageSession.isFor(id)) await new Promise(() => {})
    } else if (isForAnyone(request, schemaPath)) return // whoever that is
    pageSession.works(number)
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
