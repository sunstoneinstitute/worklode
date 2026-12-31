import { type ReactNode, useCallback, useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from "react"
import { LostAnswer } from "@/api/queries"
import { RefusalPlace } from "@/hooks/use-refusal"
import { focusIsLost } from "@/lib/focus"
import { unrecorded } from "@/lib/investigation"
import { KeepWritten } from "./keep-written"
import { focusMain } from "./main"
import { Refusal } from "./refusal"

/**
 * Around acts that somebody else's act can take off the page: a sign-off given
 * meanwhile, a newer version, a stage that moved on. The refusal such an act
 * met would go with its form or button (`useRefusal`). It is said here from
 * then on, where the reader is looking, until they dismiss it or act again, or
 * until it turns out that the act was recorded and only its answer was lost.
 * `saidElsewhere` is for a refusal that the page says already. The focus left
 * with the act: it goes to `onKept`, or to the refusal itself. What was written
 * in a form that went is kept here too (`KeepWritten`).
 */
export function KeepRefusals({ children, saidElsewhere, onKept }: { children: ReactNode; saidElsewhere?: (error: Error) => boolean; onKept?: () => void }) {
  const [error, setError] = useState<Error>()
  const box = useRef<HTMLDivElement>(null)
  const here = useRef(false)
  useLayoutEffect(() => {
    here.current = true
    return () => {
      here.current = false
    }
  }, [])
  const keep = useCallback((refusal: Error | undefined) => {
    if (here.current) setError(refusal)
    return here.current
  }, [])
  const settle = useEffectEvent(() => {
    if (!focusIsLost()) return
    if (onKept) onKept()
    else box.current?.focus()
  })
  useEffect(() => {
    if (error) settle()
  }, [error])
  function drop() {
    setError(undefined)
    if (onKept) onKept()
    else focusMain()
  }
  const takeBack = useEffectEvent(() => {
    if (box.current?.contains(document.activeElement)) drop()
    else setError(undefined)
  })
  useEffect(() => {
    if (!(error instanceof LostAnswer)) return
    let said = true
    void error.recorded.then(() => said && takeBack())
    return () => {
      said = false
    }
  }, [error])
  return (
    <RefusalPlace value={keep}>
      {error && !saidElsewhere?.(error) ? (
        <div ref={box} tabIndex={-1} className="outline-none">
          <Refusal error={error} words={unrecorded} onDismiss={drop} />
        </div>
      ) : null}
      <KeepWritten onKept={onKept}>{children}</KeepWritten>
    </RefusalPlace>
  )
}
