import { useSyncExternalStore } from "react"
import { isSignedOut, isUnanswered } from "@/api/queries"
import { pageSession } from "@/api/session"
import { linkClass } from "@/components/view/app-link"
import { asSentence } from "@/lib/sentence"

/** Red enough to notice and dark enough to read, in both themes */
export const PROBLEM_TEXT = "text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]"

/** The way back in. It opens a new tab and leads to this page there: leaving this one would lose what was typed on it. */
export function SignIn() {
  return (
    <>
      <a href={`/auth/login?next=${encodeURIComponent(location.pathname + location.search + location.hash)}`} target="_blank" rel="noreferrer" className={linkClass}>
        Sign in
      </a>{" "}
      (opens in a new tab)
    </>
  )
}

/**
 * Why a write did not go through, or that nobody knows, in the server's words.
 * `words` can put the server's own no in other words, or add to it.
 */
export function Why({ error, words = asSentence }: { error: Error; words?: (reason: string) => string }) {
  const signedOut = useSyncExternalStore(pageSession.subscribe, () => pageSession.refusals() > 0)
  if (isUnanswered(error)) return asSentence(error.message)
  if (!isSignedOut(error)) return words(error.message)
  return (
    <>
      {asSentence(error.message)}
      {signedOut ? (
        <>
          {" "}
          <SignIn />, then try again here.
        </>
      ) : (
        " You are signed in again, so you can try again here."
      )}
    </>
  )
}
