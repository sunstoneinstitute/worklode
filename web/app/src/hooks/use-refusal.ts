import { createContext, createElement, useContext, useEffect, useRef, useState } from "react"
import { useRouter } from "@tanstack/react-router"
import { toast } from "sonner"
import { ActProblem } from "@/components/view/act-problem"
import { focusMain } from "@/components/view/main"

/** Set to true by a popover as its reader closes it: they have seen what is in it */
export const ClosedByReader = createContext({ current: false })

/**
 * The place on the page for refusals whose controls have gone (`KeepRefusals`).
 * It takes the refusal, or undefined when the reader acts again. It answers
 * false when it has left the page itself.
 */
export const RefusalPlace = createContext<((error: Error | undefined) => boolean) | undefined>(undefined)

let kept: string | number | undefined

/** Takes back a refusal kept in the corner: the reader acts again, or goes to another page */
export function dismissRefusal() {
  if (kept !== undefined) toast.dismiss(kept)
  kept = undefined
}

function keep(act: string, error: Error) {
  dismissRefusal()
  kept = toast.error(`“${act}” was refused`, { description: createElement(ActProblem, { error }), duration: Infinity, closeButton: true })
}

/**
 * Sends a write that the server may refuse, for a control that shows the
 * refusal beside itself. A refusal often means that the page was out of date.
 * The page then reads its data again, and that can take the control away before
 * anyone has read the reason. The reason then goes to the `KeepRefusals` around
 * the control. Without one it stays in the corner of the window until the
 * reader dismisses it, acts again or goes to another page.
 */
export function useRefusal() {
  const [error, setError] = useState<Error>()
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
      if (last && !closed.current && !place?.(last.error) && last.path === router?.state.location.pathname) keep(last.act, last.error)
      shown.current = undefined
      // The control took the keyboard's place with it, unless its list has kept that
      if (acted.current) setTimeout(() => document.activeElement === document.body && focusMain())
    }
  }, [router, closed, place])

  /** For a control about to act again, or closed by its reader */
  function clear() {
    shown.current = undefined
    dismissRefusal()
    place?.(undefined)
    setError(undefined)
  }

  return {
    /** Why the last write was refused, for `Refusal` to show */
    error,
    clear,
    /** Sends the write and says whether it went through. `act` names it in full, as the control asked it: "Accept WL-REQ-12 v3". */
    async attempt(act: string, write: () => Promise<unknown>) {
      clear()
      acted.current = true
      try {
        await write()
        return true
      } catch (thrown) {
        const refusal = thrown instanceof Error ? thrown : new Error()
        if (mounted.current) {
          shown.current = { act, error: refusal, path: router?.state.location.pathname }
          setError(refusal)
        } else if (!place?.(refusal)) keep(act, refusal)
        return false
      }
    },
  }
}
