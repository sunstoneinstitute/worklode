import type { ReactNode, Ref } from "react"
import { linkClass } from "@/components/view/app-link"

/** A second, quieter act under the main one: closed until asked for */
export function More({ title, children, ref }: { title: string; children: ReactNode; ref?: Ref<HTMLDetailsElement> }) {
  return (
    <details ref={ref} className="min-w-0">
      <summary className={`w-fit cursor-pointer list-none rounded-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/50 [&::-webkit-details-marker]:hidden ${linkClass}`}>{title}</summary>
      <div className="max-w-xl pt-3">{children}</div>
    </details>
  )
}
