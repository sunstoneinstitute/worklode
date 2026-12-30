import { type ReactNode, useEffect, useRef, useState } from "react"
import type { Approval } from "@/api/approvals"

/**
 * The lists of approvals on a page. A decided row leaves them with the focus
 * in it, so the lists take the focus over: the reader stays where they were.
 */
export function ApprovalRows({ rows, children }: { rows: Approval[]; children: (onDecided: (id?: number) => void) => ReactNode }) {
  const lists = useRef<HTMLDivElement>(null)
  const [decided, setDecided] = useState<number>()
  const refocusedFor = useRef<number>(undefined)
  useEffect(() => {
    if (decided === refocusedFor.current || rows.some((row) => row.id === decided)) return
    refocusedFor.current = decided
    lists.current?.focus()
  }, [rows, decided])
  return (
    <div ref={lists} tabIndex={-1} className="flex min-w-0 flex-col gap-8 outline-none">
      {children(setDecided)}
    </div>
  )
}
