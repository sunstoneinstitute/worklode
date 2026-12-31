import { useEffect, useSyncExternalStore } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { sessionRefusals } from "@/api/client"
import { queryKeys } from "@/api/queries"
import { SignIn } from "@/components/view/why"

const ID = "session"

/**
 * Says that the session has ended, from the first answer that tells so until one
 * that shows there is a new session. The page stays as it is meanwhile, so what
 * was typed on it can be sent once its reader has signed in in another tab.
 */
export function SessionNotice() {
  const refusals = useSyncExternalStore(sessionRefusals.subscribe, sessionRefusals.count)
  const queryClient = useQueryClient()
  const ended = refusals > 0

  // Whoever comes back from the other tab has probably signed in there
  useEffect(() => {
    if (!ended) return
    const ask = () => {
      if (document.visibilityState === "visible") void queryClient.refetchQueries({ queryKey: queryKeys.me })
    }
    document.addEventListener("visibilitychange", ask)
    return () => document.removeEventListener("visibilitychange", ask)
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
  return null
}
