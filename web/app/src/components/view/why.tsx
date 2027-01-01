import { useSyncExternalStore } from "react"
import { isSignedOut } from "@/api/queries"
import { pageSession } from "@/api/session"
import { linkClass } from "@/components/view/app-link"
import { asSentence } from "@/lib/sentence"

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

/** Why a write did not go through, or that nobody knows, in the server's words */
export function Why({ error }: { error: Error }) {
  const signedOut = useSyncExternalStore(pageSession.subscribe, () => pageSession.refusals() > 0)
  return (
    <>
      {asSentence(error.message)}
      {!isSignedOut(error) ? null : signedOut ? (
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
