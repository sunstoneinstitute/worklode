import { type ReactNode, createContext, use, useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from "react"
import { sentence } from "@/lib/investigation"
import { ActProblem, PROBLEM_TEXT } from "./act-problem"

const Keep = createContext<((error: Error | undefined) => void) | undefined>(undefined)

/** Why an act was refused, in the server's own words, or that nobody knows whether it was recorded */
export function Refused({ error }: { error: Error | null | undefined }) {
  if (!error) return null
  return (
    <p role="alert" className={PROBLEM_TEXT}>
      <ActProblem error={error} words={(reason) => `${sentence(reason)} Nothing was recorded.`} />
    </p>
  )
}

/**
 * Around acts that somebody else's act can take off the page: a sign-off given
 * meanwhile, a newer version, a stage that moved on. The refusal such an act
 * met would go with its form or button. It is said here from then on, until
 * the reader acts again. `words` may say it in other words; null when the page
 * says it already. The focus left with the act: it goes to `onKept`, or to the
 * refusal itself.
 */
export function KeepRefusals({ children, words, onKept }: { children: ReactNode; words?: (error: Error) => ReactNode; onKept?: () => void }) {
  const [error, setError] = useState<Error>()
  const box = useRef<HTMLDivElement>(null)
  const settle = useEffectEvent(() => {
    if (document.activeElement !== document.body) return
    if (onKept) onKept()
    else box.current?.focus()
  })
  useEffect(() => {
    if (error) settle()
  }, [error])
  const own = error ? words?.(error) : null
  return (
    <Keep value={setError}>
      {own === null ? null : (
        <div ref={box} tabIndex={-1} className="outline-none">
          {own === undefined ? <Refused error={error} /> : <p role="alert">{own}</p>}
        </div>
      )}
      {children}
    </Keep>
  )
}

/**
 * For what takes an act and shows its refusal (`error`). `acting` is called when
 * a new act begins, `refused` with what it threw: once this has left the page,
 * that is kept by the KeepRefusals around it.
 */
export function useKeptRefusal(error: Error | null | undefined) {
  const keep = use(Keep)
  const shown = useRef(error)
  const gone = useRef(false)
  // Only when it changes: `refused` may know of one that `error` does not show yet
  useLayoutEffect(() => {
    shown.current = error
  }, [error])
  useLayoutEffect(() => {
    gone.current = false
    return () => {
      gone.current = true
      if (shown.current) keep?.(shown.current)
    }
  }, [keep])
  return {
    acting: () => keep?.(undefined),
    refused: (thrown: unknown) => {
      const refusal = thrown instanceof Error ? thrown : new Error()
      // It can leave in the very render that would have shown it
      if (gone.current) keep?.(refusal)
      else shown.current = refusal
    },
  }
}
