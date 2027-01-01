import { useCallback, useEffect, useRef, useState } from "react"
import { type BodyMeasure, measureBody } from "@/api/mutations"
import type { components } from "@/api/schema"

type EditorBlock = components["schemas"]["EditorBlock"]

/** How long a writer pauses before their text is measured */
export const MEASURE_AFTER_MS = 1_000

/**
 * What the server says of a plan's length (WL-REQ-172), so that its writer hears
 * of the limit before they save. `measure` takes the text as it is after each
 * change. With no `id` nothing is measured.
 */
export function usePlanLength(id: string | undefined) {
  const [length, setLength] = useState<BodyMeasure>()
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  const soft = useRef(0)
  /** Counts the texts given, so that a late answer about an older one is dropped */
  const turn = useRef(0)
  const measure = useCallback(
    (blocks: EditorBlock[], wait = MEASURE_AFTER_MS) => {
      if (id === undefined) return
      clearTimeout(timer.current)
      const mine = ++turn.current
      timer.current = setTimeout(async () => {
        // The blocks hold the text and more, so when even they are short enough
        // the server need not be asked. It counts 4 tokens to 7 characters.
        if ((JSON.stringify(blocks).length * 4) / 7 <= soft.current) return setLength(undefined)
        try {
          const now = await measureBody(id, blocks)
          if (mine !== turn.current) return
          soft.current = now.soft ?? 0
          setLength(now)
        } catch {
          // Measured again after the next change, and Save says it in any case
        }
      }, wait)
    },
    [id],
  )
  useEffect(
    () => () => {
      clearTimeout(timer.current)
      turn.current++
    },
    [],
  )
  return { length, measure }
}

const count = (n = 0) => n.toLocaleString("en-GB")

/** Says that a plan is too long to save, or longer than is good for it. The count is not read out at each change. */
export function PlanLength({ length }: { length?: BodyMeasure }) {
  const over = length?.outcome === "refused"
  return (
    <div role="status" className="text-sm empty:hidden">
      {over || length?.outcome === "warn" ? (
        <p className={over ? "text-destructive" : undefined}>
          {over
            ? `This plan is too long to save: the limit is ${count(length.hard)} tokens. Split it into several plans, or shorten it.`
            : `This plan is getting long: over ${count(length?.soft)} tokens it is better split into several plans. It can be saved up to ${count(length?.hard)}.`}{" "}
          <span aria-live="off">It has about {count(length?.tokens)} now.</span>
        </p>
      ) : null}
    </div>
  )
}
