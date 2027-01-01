import { type ReactNode, useEffect, useRef, useState } from "react"
import { takeLostFocus } from "@/lib/focus"

/**
 * Lists of records that leave when the viewer acts on them. The act's button
 * leaves too, with the focus in it, so the lists take the focus over (unless the
 * reader has moved on) and the reader stays where they were. Call `leaving(id)` once the act is done;
 * `present` is every id still listed.
 */
export function KeepFocus({ present, children }: { present: (number | undefined)[]; children: (leaving: (id?: number) => void) => ReactNode }) {
  const lists = useRef<HTMLDivElement>(null)
  const [left, setLeft] = useState<number>()
  const refocusedFor = useRef<number>(undefined)
  useEffect(() => {
    if (left === refocusedFor.current || present.includes(left)) return
    refocusedFor.current = left
    // The list can be read again well after the act: a reader who went on stays there
    takeLostFocus(lists.current)
  }, [present, left])
  return (
    <div ref={lists} tabIndex={-1} className="flex min-w-0 flex-col gap-8 outline-none">
      {children(setLeft)}
    </div>
  )
}
