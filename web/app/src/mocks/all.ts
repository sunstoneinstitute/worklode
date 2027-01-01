import { type HttpHandler, HttpResponse, http } from "msw"
import { db, resetDb } from "./db"
import { handlers as shared } from "./handlers"

/** What one `src/mocks/pages/<feature>.ts` exports */
interface PageMocks {
  handlers: HttpHandler[]
  /** Puts the feature's own dummy data back the way it started */
  reset?: () => void
}

// Each page's mocks register themselves by existing, so two pages built at
// once never edit one list. A page's handler wins over a shared one.
const pages = Object.values(import.meta.glob<PageMocks>("./pages/*.ts", { eager: true }))

// Like the server, it answers no request of a page that was loaded for somebody
// else than who is signed in
const oneReader = http.all("/api/v1/*", ({ request }) => {
  const reader = request.headers.get("X-Lode-Actor")
  if (reader && decodeURIComponent(reader) !== db.me.id) return HttpResponse.json({ error: "somebody else is signed in now" }, { status: 401 })
})

export const handlers = [oneReader, ...pages.flatMap((page) => page.handlers), ...shared]

/** Puts every page's dummy data back the way it started */
export function resetMocks() {
  resetDb()
  for (const page of pages) page.reset?.()
}
