import { type ReactNode, useId } from "react"

/** One fact on a card of its own, under a quiet heading. `aside` sits right of the heading. */
export function FactCard({ title, aside, children }: { title: string; aside?: ReactNode; children: ReactNode }) {
  const heading = useId()
  return (
    <section aria-labelledby={heading} className="flex min-w-0 flex-col gap-3 rounded-card bg-surface p-5 text-sm text-text-primary">
      <div className="flex flex-wrap items-center justify-between gap-x-5 gap-y-1 text-text-primary/75">
        <h2 id={heading}>{title}</h2>
        {aside}
      </div>
      {children}
    </section>
  )
}
