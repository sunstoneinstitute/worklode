import { useEffect, useRef, useSyncExternalStore } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { isSignedOut, queryKeys, useMe } from "@/api/queries"
import { pageSession } from "@/api/session"
import { SignIn } from "@/components/view/why"

const ID = "session"
/** How often a page whose session has ended asks whether there is one again, while it can be seen */
const ASK_MS = 10_000

/**
 * Says that the session has ended, from the first answer that tells so until one
 * that shows there is a new session. The page stays as it is meanwhile, so what
 * was typed on it can be sent once its reader has signed in in another tab. What
 * could not be read without a session is then read again.
 *
 * It asks who is signed in whenever the reader comes back to the page, and every
 * few seconds while nobody is, for a page that was in sight all along. When it is
 * somebody else, `pageSession` loads the page again, and this says why.
 */
export function SessionNotice() {
  const refusals = useSyncExternalStore(pageSession.subscribe, pageSession.refusals)
  const queryClient = useQueryClient()
  const { id, name } = useMe()
  const ended = refusals > 0
  const readAgainAt = useRef(0)

  useEffect(() => {
    const ask = () => {
      if (!document.hidden) void queryClient.refetchQueries({ queryKey: queryKeys.me }, { cancelRefetch: false })
    }
    document.addEventListener("visibilitychange", ask)
    window.addEventListener("focus", ask)
    // The session may have ended because somebody else signed in
    if (ended) ask()
    const asking = ended ? setInterval(ask, ASK_MS) : undefined
    return () => {
      document.removeEventListener("visibilitychange", ask)
      window.removeEventListener("focus", ask)
      clearInterval(asking)
    }
  }, [ended, queryClient])

  useEffect(() => {
    if (!ended) return
    return () => {
      // Never twice in a row, should an answer be refused although there is a session
      if (Date.now() - readAgainAt.current < 1_000) return
      readAgainAt.current = Date.now()
      void queryClient.invalidateQueries({ predicate: ({ state }) => isSignedOut(state.error) })
    }
  }, [ended, queryClient])

  useEffect(() => {
    if (refusals === 0) return void toast.dismiss(ID)
    // Each refusal brings it back, if the reader had dismissed it
    toast.error("Your session has ended", {
      id: ID,
      description: (
        <>
          Nothing is recorded until you sign in. <SignIn />, then go on here. What you typed stays on this page.
        </>
      ),
      duration: Infinity,
      closeButton: true,
    })
  }, [refusals])

  useEffect(() => {
    if (!pageSession.takeChanged()) return
    toast.info(`You are signed in as ${name || id} now`, {
      description: "This page was open for somebody else, so it was loaded again. Text that was typed on it and not sent is gone.",
      duration: Infinity,
      closeButton: true,
    })
  }, [id, name])
  return null
}
