import { XIcon } from "lucide-react"
import { Why } from "./why"

/** Why an act did not go through, until the reader dismisses it. `useRefusal` keeps the error. */
export function Refusal({ error, onDismiss }: { error: Error; onDismiss: () => void }) {
  return (
    <span className="inline-flex max-w-full items-start gap-1 text-left">
      <span role="alert" className="min-w-0 wrap-anywhere text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]">
        <Why error={error} />
      </span>
      <button
        type="button"
        aria-label="Dismiss this message"
        title="Dismiss"
        onClick={onDismiss}
        className="flex size-6 shrink-0 cursor-pointer items-center justify-center rounded-md text-text-primary/75 outline-none hover:bg-secondary hover:text-text-primary focus-visible:ring-3 focus-visible:ring-ring/80"
      >
        <XIcon aria-hidden="true" className="size-3.5" />
      </button>
    </span>
  )
}
