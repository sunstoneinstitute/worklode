import { useLayoutEffect, useRef } from "react"

/** How long an act stands on the page before a click counts for it: the time of a slow double click */
export const AIM = { ms: 600 }

let answered = -Infinity

/** Call it when an act has its answer. What the act changed can move the rest of the page under the pointer. */
export function actAnswered() {
  answered = performance.now()
}

/**
 * Tells a click that was meant for this act from one that was on its way to
 * something else: the second half of a double click, or a click on a button
 * that turned into the next act just before. `act` names the act. The function
 * says yes once that act has stood there for a moment.
 */
export function useAimed(act: string) {
  const since = useRef(Infinity)
  useLayoutEffect(() => {
    since.current = performance.now()
  }, [act])
  return () => performance.now() - Math.max(since.current, answered) >= AIM.ms
}
