import { type ReactNode, useState } from "react"

/** A closed part of a page whose content is read from the server only once someone opens it */
export function LazyDetails({ title, count, children }: { title: string; count?: number; children: () => ReactNode }) {
  const [opened, setOpened] = useState(false)
  return (
    <details className="min-w-0 border-t border-divider-line/25 pt-3" onToggle={(e) => e.currentTarget.open && setOpened(true)}>
      <summary className="w-fit cursor-pointer rounded-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/80">
        {title}
        {count === undefined ? null : <span className="ml-1.5 text-text-primary/75">{count}</span>}
      </summary>
      <div className="pt-3">{opened ? children() : null}</div>
    </details>
  )
}
