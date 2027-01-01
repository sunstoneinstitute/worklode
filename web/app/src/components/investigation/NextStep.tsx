import { type ReactNode, type Ref, useImperativeHandle, useRef } from "react"
import { Chip } from "@/components/view/chip"
import { KeepRefusals } from "@/components/view/kept-refusal"
import type { FreeFocus } from "@/lib/focus"

export interface NextStepHandle {
  /** Moves the focus here after an act, so the new state is read out. `free` may say no (`watchFocus`). */
  focus: (free?: FreeFocus) => void
}

/**
 * The one answer to "what happens next": who acts, and the act itself. The
 * first thing on a dossier and on a project's path.
 */
export function NextStep({
  title,
  mine = false,
  refusalSaid,
  children,
  ref,
}: {
  title: string
  /** The reader is the one to act */
  mine?: boolean
  /** The page says this refusal already, though its act has left the page */
  refusalSaid?: (error: Error) => boolean
  children?: ReactNode
  ref?: Ref<NextStepHandle>
}) {
  const heading = useRef<HTMLHeadingElement>(null)
  const focus = (free: FreeFocus = () => true) => requestAnimationFrame(() => free() && heading.current?.focus())
  useImperativeHandle(ref, () => ({ focus }))
  return (
    <section
      aria-label="What happens next"
      className="flex min-w-0 flex-col gap-4 rounded-card border-l-4 border-highlight bg-surface p-5 md:p-panel"
    >
      <div className="flex flex-col gap-1.5">
        <div className="flex flex-wrap items-center gap-2">
          <p className="text-13 font-medium text-text-primary/75">What happens next</p>
          {mine ? <Chip tone="warn">Your turn</Chip> : null}
        </div>
        <h2 ref={heading} tabIndex={-1} className="text-lg leading-snug font-medium outline-none wrap-anywhere">
          {title}
        </h2>
      </div>
      <KeepRefusals saidElsewhere={refusalSaid} onKept={() => focus()}>{children}</KeepRefusals>
    </section>
  )
}
