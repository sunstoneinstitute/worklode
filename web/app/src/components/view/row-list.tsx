import type { ReactNode } from "react"
import { cn } from "cn"

/** A card of records, one under the other */
export function RowList({ label, children }: { label: string; children: ReactNode }) {
  return (
    <ul aria-label={label} className="flex min-w-0 flex-col divide-y divide-divider-line/30 rounded-card bg-surface px-5">
      {children}
    </ul>
  )
}

/**
 * One record of a RowList: what it is, and at the right its state and acts,
 * which drop below on a phone. `id` makes it a link target (`#COW-DEL-3`).
 */
export function Row({ id, marked, side, children }: { id?: string; marked?: boolean; side?: ReactNode; children: ReactNode }) {
  return (
    <li
      id={id}
      className={cn(
        "flex scroll-mt-32 flex-col gap-3 py-4 sm:flex-row sm:items-start sm:justify-between sm:gap-8",
        marked && "-mx-5 bg-highlight/8 px-5",
      )}
    >
      <div className="flex min-w-0 flex-col gap-1">{children}</div>
      {side ? <div className="flex min-w-0 flex-col items-start gap-1.5 sm:max-w-1/2 sm:shrink-0 sm:items-end sm:text-right sm:[&>span]:justify-end">{side}</div> : null}
    </li>
  )
}
