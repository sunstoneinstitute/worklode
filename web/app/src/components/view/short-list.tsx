import type { ReactNode } from "react"

// Rows a card shows at once; the rest open below them
const SHOWN = 5

/** A list inside a card that shows its first rows, and the rest under "3 more to finish". `label` names it for a screen reader. */
export function ShortList<T>({ items, label, more, children }: { items: T[]; label: string; more: string; children: (item: T) => ReactNode }) {
  const rows = (part: T[], name: string) => (
    <ul aria-label={name} className="flex min-w-0 flex-col gap-2">
      {part.map((item, index) => (
        <li key={index} className="min-w-0 wrap-anywhere">
          {children(item)}
        </li>
      ))}
    </ul>
  )
  if (items.length <= SHOWN) return rows(items, label)
  return (
    <>
      {rows(items.slice(0, SHOWN), label)}
      <details>
        <summary className="cursor-pointer rounded-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/80">
          {items.length - SHOWN} {more}
        </summary>
        <div className="pt-2">{rows(items.slice(SHOWN), `${label}, the rest`)}</div>
      </details>
    </>
  )
}
