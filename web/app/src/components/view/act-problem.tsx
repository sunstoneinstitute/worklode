import { HttpError } from "@/api/queries"
import { linkClass } from "./app-link"

/** Red enough to notice and dark enough to read, in both themes */
export const PROBLEM_TEXT = "text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]"

/** What became of an act that failed: the server said no, it asked to sign in, or no answer came */
export function problemOf(error: Error): "refused" | "signed-out" | "unknown" {
  if (error instanceof HttpError) return error.status === 401 ? "signed-out" : error.status < 500 ? "refused" : "unknown"
  // What fetch throws when no answer came
  return error instanceof TypeError ? "unknown" : "refused"
}

/**
 * Why an act failed, in words a person can use. A refusal is the server's own
 * reason, which `words` may turn into a sentence. Without an answer the act may
 * have been recorded all the same, so the reader is told to look first.
 */
export function ActProblem({ error, words = (reason) => reason }: { error: Error; words?: (reason: string) => string }) {
  switch (problemOf(error)) {
    case "signed-out":
      return (
        <>
          You are signed out, so nothing was recorded.{" "}
          {/* A new tab keeps what was typed here */}
          <a href={`/auth/login?next=${encodeURIComponent(location.pathname + location.search)}`} target="_blank" rel="noreferrer" className={linkClass}>
            Sign in again in a new tab
          </a>
          , then come back and try again.
        </>
      )
    case "unknown":
      return "The connection failed. Check above whether it was saved, then try again."
    default:
      // An answer without a reason has only its status line: "403 Forbidden"
      return words(/^\d{3}(\s|$)/.test(error.message) || !error.message ? "The request was refused." : error.message)
  }
}
