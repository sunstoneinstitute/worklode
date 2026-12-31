import { XIcon } from "lucide-react"
import { ActProblem, PROBLEM_TEXT } from "./act-problem"

/**
 * Why an act was refused, beside what took it (`useRefusal` keeps the error).
 * Beside a button the reader can dismiss it; in a form it goes with the next try.
 */
export function Refusal({ error, words, onDismiss }: { error: Error; words?: (reason: string) => string; onDismiss?: () => void }) {
  return (
    <span className="inline-flex max-w-full items-start gap-1 text-left">
      <span role="alert" className={`min-w-0 wrap-anywhere ${PROBLEM_TEXT}`}>
        <ActProblem error={error} words={words} />
      </span>
      {onDismiss ? (
        <button
          type="button"
          aria-label="Dismiss this message"
          title="Dismiss"
          onClick={onDismiss}
          className="flex size-6 shrink-0 cursor-pointer items-center justify-center rounded-md text-text-primary/75 outline-none hover:bg-secondary hover:text-text-primary focus-visible:ring-3 focus-visible:ring-ring/80"
        >
          <XIcon aria-hidden="true" className="size-3.5" />
        </button>
      ) : null}
    </span>
  )
}
