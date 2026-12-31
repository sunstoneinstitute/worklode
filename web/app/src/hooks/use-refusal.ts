import { createContext, useContext, useEffect, useRef, useState } from "react"
import { useRouter } from "@tanstack/react-router"
import { focusMain } from "@/components/view/main"
import { dismissRefusals, keepRefusal } from "@/lib/corner"

/** Set to true by a popover as its reader closes it: they have seen what is in it */
export const ClosedByReader = createContext({ current: false })

/**
 * The place on the page for failures whose controls have gone (`KeepRefusals`).
 * It takes the error, or undefined when the reader acts again. It answers
 * false when it has left the page itself.
 */
export const RefusalPlace = createContext<((error: Error | undefined) => boolean) | undefined>(undefined)

/**
 * Sends a write that may fail, for a control that says so beside itself. A
 * refusal often means that the page was out of date, and an answer that got lost
 * may hide a write that was recorded. The page then reads its data again, and
 * that can take the control away before anyone has read the reason. The reason
 * then goes to the `KeepRefusals` around the control. Without one it stays in
 * the corner of the window (`src/lib/corner.tsx`).
 */
export function useRefusal() {
  const [failed, setFailed] = useState<Error | null>(null)
  const router = useRouter({ warn: false }) as ReturnType<typeof useRouter> | null
  const closed = useContext(ClosedByReader)
  const place = useContext(RefusalPlace)
  const mounted = useRef(false)
  const acted = useRef(false)
  const shown = useRef<{ act: string; error: Error; path?: string }>(undefined)

  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      const last = shown.current
      if (last && !closed.current && !place?.(last.error) && last.path === router?.state.location.pathname) keepRefusal(last.act, last.error)
      shown.current = undefined
      // The control took the keyboard's place with it, unless its list has kept that
      if (acted.current) setTimeout(() => document.activeElement === document.body && focusMain())
    }
  }, [router, closed, place])

  /** For a control about to act again, or closed by its reader */
  function clear() {
    shown.current = undefined
    dismissRefusals()
    place?.(undefined)
    setFailed(null)
  }

  return {
    /** Why the last write failed, null when it did not */
    failed,
    clear,
    /** Sends the write and says whether it went through. `act` names it in full, as the control asked it: "Accept WL-REQ-12 v3". */
    async attempt(act: string, write: () => Promise<unknown>) {
      clear()
      acted.current = true
      try {
        await write()
        return true
      } catch (thrown) {
        const error = thrown instanceof Error ? thrown : new Error("Something went wrong, so it is not known whether this was recorded.")
        if (mounted.current) {
          shown.current = { act, error, path: router?.state.location.pathname }
          setFailed(error)
        } else if (!place?.(error)) keepRefusal(act, error)
        return false
      }
    },
  }
}
