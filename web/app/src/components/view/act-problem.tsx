import { HttpError } from "@/api/queries"
import { asSentence } from "@/lib/sentence"
import { linkClass } from "./app-link"

/** Red enough to notice and dark enough to read, in both themes */
export const PROBLEM_TEXT = "text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]"

/** What became of an act that failed: the server said no, it asked to sign in, or nobody knows because no answer came */
export function problemOf(error: Error): "refused" | "signed-out" | "unknown" {
  if (error instanceof HttpError) return error.status === 401 ? "signed-out" : error.status < 500 ? "refused" : "unknown"
  // What fetch throws when no answer came, which the client puts in words
  return (error.cause ?? error) instanceof TypeError ? "unknown" : "refused"
}

/** The client's advice for a read, which is safe to repeat at once */
const ADVICE = / (?:Check your connection and try|Try) again(?: in a moment)?\.$/

/**
 * Why an act failed, in words a person can use. A refusal is the server's own
 * reason, which `words` may turn into other words. Without an answer the act may
 * have been recorded all the same, so the reader is told to look first.
 */
export function ActProblem({ error, words = asSentence }: { error: Error; words?: (reason: string) => string }) {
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
      return `${asSentence(error.message.replace(ADVICE, "") || "The server did not answer")} Check on this page whether it was saved, then try again.`
    default:
      return words(error.message || "The request was refused.")
  }
}
