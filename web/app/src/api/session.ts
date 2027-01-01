import { clearDrafts } from "@/lib/drafts"

/** Full-page navigation, behind an object so tests can spy on it. */
export const browser = {
  assign: (url: string) => window.location.assign(url),
  reload: () => window.location.reload(),
}

/** Set over a reload that followed a change of reader, so the new page can say why it was loaded again */
const CHANGED = "worklode:v1:reader-changed"

/** Who this page was loaded for: an actor's id, "" on an instance without sign-in, undefined until the server has said */
let reader: string | undefined
let refusals = 0
let leaving = false
/** The request sent last, and the last one of those that were refused, by number */
let sent = 0
let refusedSent = 0
const watchers = new Set<() => void>()

function tell() {
  for (const watcher of [...watchers]) watcher()
}

function count(now: number) {
  if (now === refusals) return
  refusals = now
  tell()
}

/**
 * The session as the page's own requests find it. A page belongs to the person
 * it was loaded for: what is on it was read as them, and typed by them. When
 * their session ends it stays, and goes on once they are back. When somebody
 * else is signed in instead, it is loaded again from nothing.
 */
export const pageSession = {
  reader: () => reader,
  /** How many answers since the last good one said that nobody is signed in. 0 while the session lasts. */
  refusals: () => refusals,
  /** Whether the reader is still signed in, as far as the page knows. What they type may be kept in the browser only then. */
  lasts: () => refusals === 0 && !leaving,
  subscribe(watcher: () => void) {
    watchers.add(watcher)
    return () => void watchers.delete(watcher)
  },
  /** A request goes out. Its number goes with its answer. */
  sends: () => ++sent,
  /** The answer to that request was a 401. `asked` is for the question who is signed in, which goes out again and again until somebody is: that nobody is yet is no news. */
  refused(request: number, { asked = false } = {}) {
    // WL-REQ-1813: drafts can hold unpublished work, so none outlives its session
    clearDrafts()
    if (asked && refusals > 0) return
    refusedSent = Math.max(refusedSent, request)
    count(refusals + 1)
  },
  /** That request was answered, so there is a session, unless it ended since: a slow answer can come after the refusal of a later request */
  works(request: number) {
    if (request > refusedSent) count(0)
  },
  /**
   * The server says who is signed in. False when it is somebody else than this
   * page was loaded for, and then the page is on its way out: nothing may show
   * who is signed in now on it.
   */
  isFor(actor: string) {
    reader ??= actor
    clearDrafts({ except: actor })
    if (reader === actor) return true
    if (!leaving) {
      leaving = true
      tell()
      try {
        // Which rows the last reader had open, and the like
        sessionStorage.clear()
        sessionStorage.setItem(CHANGED, "1")
      } catch {
        // Blocked storage holds nothing of theirs
      }
      browser.reload()
    }
    return false
  },
  /** Whether this page was loaded again because the reader changed. Says so once. */
  takeChanged() {
    try {
      const changed = sessionStorage.getItem(CHANGED) !== null
      sessionStorage.removeItem(CHANGED)
      return changed
    } catch {
      return false
    }
  },
  /** The next page starts here in the same document: for tests, the mocks' switch of persons and the try page */
  reset() {
    reader = undefined
    refusals = sent = refusedSent = 0
    leaving = false
  },
}
