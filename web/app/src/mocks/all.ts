import type { HttpHandler } from "msw"
import { resetDb } from "./db"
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

export const handlers = [...pages.flatMap((page) => page.handlers), ...shared]

/** Puts every page's dummy data back the way it started */
export function resetMocks() {
  resetDb()
  for (const page of pages) page.reset?.()
}
