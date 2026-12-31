import { createContext, useContext, useEffect, useEffectEvent, useRef, useState } from "react"
import { useRouter } from "@tanstack/react-router"
import { focusMain } from "@/components/view/main"
import { dismissRefusals, keepRefusal, keepWords } from "@/lib/corner"

/** Set to true by a popover as its reader closes it: they have seen what is in it */
export const ClosedByReader = createContext({ current: false })

/**
 * Sends a write that may fail, for a control that says so beside itself. A
 * refusal often means that the page was out of date, and an answer that got lost
 * may hide a write that was recorded. The page then reads its data again, and
 * that can take the control away before anyone has read the reason. The reason
 * then stays in the corner of the window (`src/lib/corner.tsx`).
 *
 * A form passes what is typed in it. Those words go to the corner too when the
 * form leaves the page, also when somebody else was first while they were still
 * being written.
 */
export function useRefusal(form?: { act: string; words: string }) {
  const [failed, setFailed] = useState<Error | null>(null)
  const router = useRouter({ warn: false }) as ReturnType<typeof useRouter> | null
  const closed = useContext(ClosedByReader)
  const mounted = useRef(false)
  const acted = useRef(false)
  const sending = useRef(false)
  const shown = useRef<{ act: string; error: Error }>(undefined)
  /** The words that need no keeping: recorded, or given up by their writer */
  const settled = useRef("")

  const keep = useEffectEvent(() => {
    const { act = "", words = "" } = form ?? {}
    const unsent = words.trim() && words !== settled.current ? words : ""
    if (shown.current) keepRefusal(shown.current.act, shown.current.error, unsent)
    // A write on its way answers for itself
    else if (unsent && !sending.current) keepWords(act, unsent)
  })

  useEffect(() => {
    mounted.current = true
    const path = router?.state.location.pathname
    return () => {
      mounted.current = false
      if (path === router?.state.location.pathname && !closed.current) keep()
      shown.current = undefined
      // The control took the keyboard's place with it, unless its list has kept that
      if (acted.current) setTimeout(() => document.activeElement === document.body && focusMain())
    }
  }, [router, closed])

  /** For a control about to act again, or closed by its reader */
  function clear() {
    shown.current = undefined
    dismissRefusals()
    setFailed(null)
  }

  return {
    /** Why the last write failed, null when it did not */
    failed,
    clear,
    /** For a form whose writer cancels it, words and all */
    drop() {
      settled.current = form?.words ?? ""
      clear()
    },
    /** Sends the write. `act` names it in full, as the control asked it: "Accept WL-REQ-12 v3". */
    async attempt(act: string, write: () => Promise<unknown>) {
      const words = form?.words
      clear()
      acted.current = true
      sending.current = true
      try {
        await write()
        settled.current = words ?? ""
      } catch (thrown) {
        const error = thrown instanceof Error ? thrown : new Error("Something went wrong, so it is not known whether this was recorded.")
        if (!mounted.current) return keepRefusal(act, error, words)
        shown.current = { act, error }
        setFailed(error)
      } finally {
        sending.current = false
      }
    },
  }
}
