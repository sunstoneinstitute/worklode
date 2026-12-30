import { createContext, useContext, useEffect, useRef, useState } from "react"
import { useRouter } from "@tanstack/react-router"
import { toast } from "sonner"
import { focusMain } from "@/components/view/main"
import { asSentence } from "@/lib/sentence"

/** Set to true by a popover as its reader closes it: they have seen what is in it */
export const ClosedByReader = createContext({ current: false })

let kept: string | number | undefined

/** Takes back a refusal kept in the corner: the reader acts again, or goes to another page */
export function dismissRefusal() {
  if (kept !== undefined) toast.dismiss(kept)
  kept = undefined
}

function keep(act: string, reason: string) {
  dismissRefusal()
  kept = toast.error(`“${act}” was refused`, { description: reason, duration: Infinity, closeButton: true })
}

/**
 * Sends a write that the server may refuse, for a control that shows the
 * refusal beside itself. A refusal often means that the page was out of date.
 * The page then reads its data again, and that can take the control away before
 * anyone has read the reason. The reason then stays in the corner of the window
 * until the reader dismisses it, acts again or goes to another page.
 */
export function useRefusal() {
  const [reason, setReason] = useState("")
  const router = useRouter({ warn: false }) as ReturnType<typeof useRouter> | null
  const closed = useContext(ClosedByReader)
  const mounted = useRef(false)
  const acted = useRef(false)
  const shown = useRef<{ act: string; reason: string; path?: string }>(undefined)

  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      const last = shown.current
      if (last && last.path === router?.state.location.pathname && !closed.current) keep(last.act, last.reason)
      shown.current = undefined
      // The control took the keyboard's place with it, unless its list has kept that
      if (acted.current) setTimeout(() => document.activeElement === document.body && focusMain())
    }
  }, [router, closed])

  /** For a control about to act again, or closed by its reader */
  function clear() {
    shown.current = undefined
    dismissRefusal()
    setReason("")
  }

  return {
    /** Why the last write was refused, "" when it was not */
    reason,
    clear,
    /** Sends the write. `act` names it in full, as the control asked it: "Accept WL-REQ-12 v3". */
    async attempt(act: string, write: () => Promise<unknown>) {
      clear()
      acted.current = true
      try {
        await write()
      } catch (error) {
        const said = error instanceof Error && error.message ? asSentence(error.message) : "The request was refused."
        if (!mounted.current) return keep(act, said)
        shown.current = { act, reason: said, path: router?.state.location.pathname }
        setReason(said)
      }
    },
  }
}
