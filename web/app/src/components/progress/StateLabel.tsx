import { cn } from "cn"
import { sectionState } from "./states"

export function StateSwatch({ state }: { state?: string }) {
  return <span aria-hidden="true" className={cn("inline-block size-3 shrink-0 rounded-xs border", sectionState(state).fill)} />
}

/** The swatch with its name beside it, so the colour never carries the meaning alone */
export function StateLabel({ state }: { state?: string }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      <StateSwatch state={state} />
      {sectionState(state).label}
    </span>
  )
}
