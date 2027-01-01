import { createContext, useContext, useEffect, useEffectEvent, useRef, useState } from "react"
import { useRouter } from "@tanstack/react-router"
import { LostAnswer } from "@/api/queries"
import { focusMain } from "@/components/view/main"
import { dismissRefusals, keepLaterWords, keepRefusal, keepWords, takeBack } from "@/lib/corner"

interface Failure {
  act: string
  error: Error
  /** What the form held when it was sent, and when it left the page */
  sent: string
  words?: string
  /** Its line in the corner, once it is there */
  corner?: string | number
}

/** Set to true by a popover as its reader closes it: they have seen what is in it */
export const ClosedByReader = createContext({ current: false })

/**
 * Sends a write that may fail, for a control that says so beside itself. A
 * refusal often means that the page was out of date, and an answer that got lost
 * may hide a write that was recorded. The page then reads its data again, and
 * that can take the control away before anyone has read the reason. The reason
 * then stays in the corner of the window (`src/lib/corner.tsx`). It goes from
 * either place when it turns out that the write was recorded (`LostAnswer`).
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
  const shown = useRef<Failure>(undefined)
  /** The words that need no keeping: recorded, or given up by their writer */
  const settled = useRef("")
  /** What was sent turned out to be recorded, so words that differ were typed after it */
  const late = useRef(false)

  const keep = useEffectEvent(() => {
    const { act = "", words = "" } = form ?? {}
    const unsent = words.trim() && words !== settled.current ? words : ""
    if (shown.current) {
      shown.current.words = unsent
      shown.current.corner = keepRefusal(shown.current.act, shown.current.error, unsent)
    }
    // A write on its way answers for itself
    else if (unsent && !sending.current) (late.current ? keepLaterWords : keepWords)(act, unsent)
  })

  /** The write that nobody knew the outcome of was recorded: nothing says otherwise any more */
  function recorded(failure: Failure) {
    if (failure.corner !== undefined) {
      if (takeBack(failure.corner) && failure.words && failure.words !== failure.sent) keepLaterWords(failure.act, failure.words)
    } else if (shown.current === failure) {
      shown.current = undefined
      settled.current = failure.sent
      late.current = true
      setFailed(null)
    }
  }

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
      late.current = false
      acted.current = true
      sending.current = true
      try {
        await write()
        settled.current = words ?? ""
      } catch (thrown) {
        const error = thrown instanceof Error ? thrown : new Error("Something went wrong, so it is not known whether this was recorded.")
        const failure: Failure = { act, error, sent: words ?? "", words }
        if (error instanceof LostAnswer) void error.recorded.then(() => recorded(failure))
        if (!mounted.current) failure.corner = keepRefusal(act, error, words)
        else {
          shown.current = failure
          setFailed(error)
        }
      } finally {
        sending.current = false
      }
    },
  }
}
