import { type ReactNode, useEffect, useId, useLayoutEffect, useRef, useState } from "react"
import { cn } from "cn"
import { Button } from "@/components/ui/button"
import { actAnswered, useAimed } from "@/hooks/use-aimed"
import { watchFocus } from "@/lib/focus"
import { asSentence } from "@/lib/sentence"
import { ActProblem } from "./act-problem"
import { useKeptRefusal } from "./kept-refusal"

/**
 * A write that asks before it acts (WL-REQ-1337). The first click turns the
 * button, in place, into the act named in full with Confirm and Cancel.
 * Cancel, Escape or a click elsewhere restores it. While the write is in
 * flight it is busy and ignores clicks. It never applies the result itself:
 * `onConfirm` writes and refreshes the queries. A refusal restores the button
 * and shows the server's reason beside it.
 *
 * The second click of a double click, or a key still held, never answers the
 * question the first one asked (`useAimed`).
 *
 * `disabledReason` draws it disabled, never hidden. A mouse reads the reason as
 * hover text, a touch screen and a narrow window as a line under the button, and
 * the keyboard on focus. `reasonId` names the element that already says the
 * reason on the page; the button then points at that and prints nothing.
 *
 * `subject` names the version the question is about. When it changes under an
 * open question the button is a button again, so a question about one version
 * never turns into one about the next.
 *
 * `overlay` is for a button in a dense row: from `sm` up the question is laid
 * over the button, ending at its right edge, so nothing around it moves.
 */
export function TwoStepButton({
  children,
  confirm,
  onConfirm,
  disabledReason,
  reasonId,
  subject,
  variant = "default",
  size = "default",
  overlay = false,
}: {
  children: ReactNode
  /** The act named in full, without a question mark: "Accept WL-REQ-12 v3" */
  confirm: string
  onConfirm: () => Promise<unknown>
  disabledReason?: string
  reasonId?: string
  subject?: string
  variant?: "default" | "outline" | "destructive"
  size?: "default" | "sm" | "xs"
  overlay?: boolean
}) {
  const [step, setStep] = useState<"idle" | "armed" | "sending">("idle")
  const [error, setError] = useState<Error>()
  const box = useRef<HTMLSpanElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const refocus = useRef(false)
  const ownReasonId = useId()
  const { acting, refused } = useKeptRefusal(error)
  const aimed = useAimed(`${step} ${confirm} ${subject ?? ""}`)

  // Why it cannot be used now says more than why it was refused before
  if (disabledReason && error) setError(undefined)

  const asked = useRef(subject)
  useLayoutEffect(() => {
    if (asked.current === subject) return
    asked.current = subject
    if (step !== "armed") return
    refocus.current = !!box.current?.contains(document.activeElement)
    setStep("idle")
  }, [subject, step])
  // In the same moment as the question goes, so the focus is never nowhere
  useLayoutEffect(() => {
    if (step === "idle" && refocus.current) {
      refocus.current = false
      trigger.current?.focus()
    }
  }, [step])
  useEffect(() => {
    if (step !== "armed") return
    const cancel = (event: KeyboardEvent | PointerEvent) => {
      if (event instanceof KeyboardEvent) {
        if (event.key !== "Escape") return
        refocus.current = true
      } else if (box.current?.contains(event.target as Node)) return
      setStep("idle")
    }
    document.addEventListener("keydown", cancel)
    document.addEventListener("pointerdown", cancel)
    return () => {
      document.removeEventListener("keydown", cancel)
      document.removeEventListener("pointerdown", cancel)
    }
  }, [step])

  async function send() {
    const free = watchFocus()
    setStep("sending")
    setError(undefined)
    try {
      await onConfirm()
    } catch (e) {
      setError(e instanceof Error ? e : new Error())
      refused(e)
    }
    actAnswered()
    refocus.current = free()
    setStep("idle")
  }

  if (disabledReason) {
    return (
      // The hover text is on the span: the button takes no pointer events
      <span title={disabledReason} className="relative inline-flex max-w-full flex-col items-start gap-1">
        <Button
          ref={trigger}
          type="button"
          variant={variant}
          size={size}
          // Not `disabled`, which would keep the keyboard from reaching it
          aria-disabled="true"
          aria-describedby={reasonId ?? ownReasonId}
          className="peer pointer-events-none opacity-50"
        >
          {children}
        </Button>
        {reasonId ? null : (
          <span
            id={ownReasonId}
            className={cn(
              "hidden max-w-64 text-13 text-text-primary/75 max-sm:block pointer-coarse:block",
              // With a mouse and room it is laid over the page, so focus moves nothing
              "peer-focus-visible:block sm:pointer-fine:absolute sm:pointer-fine:top-full sm:pointer-fine:right-0 sm:pointer-fine:z-30 sm:pointer-fine:mt-1.5 sm:pointer-fine:w-max sm:pointer-fine:rounded-lg sm:pointer-fine:bg-popover sm:pointer-fine:px-3 sm:pointer-fine:py-2 sm:pointer-fine:text-popover-foreground sm:pointer-fine:shadow-md sm:pointer-fine:ring-1 sm:pointer-fine:ring-border",
            )}
          >
            {asSentence(disabledReason)}
          </span>
        )}
      </span>
    )
  }

  return (
    <span className={cn("inline-flex flex-wrap items-center gap-2", overlay && "relative")}>
      {step === "idle" || overlay ? (
        <Button
          ref={trigger}
          type="button"
          variant={variant}
          size={size}
          // Under an overlay it stays, unseen, to hold its place. Its visibility
          // must not be a transition: a button still turning visible takes no focus.
          className={cn(overlay && "transition-colors", step !== "idle" && "invisible max-sm:hidden")}
          onClick={() => {
            if (!aimed()) return
            setError(undefined)
            acting()
            setStep("armed")
          }}
        >
          {children}
        </Button>
      ) : null}
      {step === "idle" ? null : (
        <span
          ref={box}
          role="group"
          aria-label={confirm}
          aria-busy={step === "sending"}
          className={cn(
            "inline-flex flex-wrap items-center gap-2 rounded-2xl bg-secondary px-3 py-1",
            overlay && "sm:absolute sm:top-1/2 sm:right-0 sm:z-30 sm:w-max sm:-translate-y-1/2 sm:shadow-md sm:ring-1 sm:ring-border",
          )}
        >
          <span>{confirm}?</span>
          <Button
            type="button"
            size="sm"
            variant={variant === "destructive" ? "destructive" : "default"}
            autoFocus
            disabled={step === "sending"}
            onKeyDown={(event) => {
              if (event.repeat) event.preventDefault()
            }}
            onClick={() => {
              if (aimed()) void send()
            }}
          >
            {step === "sending" ? "Working…" : "Confirm"}
          </Button>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={step === "sending"}
            onClick={() => {
              if (!aimed()) return
              refocus.current = true
              setStep("idle")
            }}
          >
            Cancel
          </Button>
        </span>
      )}
      {error ? (
        <span role="alert" className="text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]">
          <ActProblem error={error} />
        </span>
      ) : null}
    </span>
  )
}
