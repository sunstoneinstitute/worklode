import { type ReactNode, useEffect, useRef, useState } from "react"
import { cn } from "cn"
import { Button } from "@/components/ui/button"
import { ActProblem } from "./act-problem"

/**
 * A write that asks before it acts (WL-REQ-1337). The first click turns the
 * button, in place, into the act named in full with Confirm and Cancel.
 * Cancel, Escape or a click elsewhere restores it. While the write is in
 * flight it is busy and ignores clicks. It never applies the result itself:
 * `onConfirm` writes and refreshes the queries. A refusal restores the button
 * and shows the server's reason beside it.
 *
 * `disabledReason` draws it disabled with the reason as its hover text and
 * its description for screen readers; a button the viewer cannot use is
 * never hidden.
 *
 * `overlay` is for a button in a dense row: from `sm` up the question is laid
 * over the button, ending at its right edge, so nothing around it moves.
 */
export function TwoStepButton({
  children,
  confirm,
  onConfirm,
  disabledReason,
  variant = "default",
  size = "default",
  overlay = false,
}: {
  children: ReactNode
  /** The act named in full, without a question mark: "Accept WL-REQ-12 v3" */
  confirm: string
  onConfirm: () => Promise<unknown>
  disabledReason?: string
  variant?: "default" | "outline" | "destructive"
  size?: "default" | "sm" | "xs"
  overlay?: boolean
}) {
  const [step, setStep] = useState<"idle" | "armed" | "sending">("idle")
  const [error, setError] = useState<Error>()
  const box = useRef<HTMLSpanElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const refocus = useRef(false)

  useEffect(() => {
    if (step === "idle" && refocus.current) {
      refocus.current = false
      trigger.current?.focus()
    }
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
    setStep("sending")
    setError(undefined)
    try {
      await onConfirm()
    } catch (e) {
      setError(e instanceof Error ? e : new Error())
    }
    refocus.current = true
    setStep("idle")
  }

  if (disabledReason) {
    // The span carries the reason: a disabled button gets no pointer events
    return (
      <span title={disabledReason}>
        <Button type="button" variant={variant} size={size} disabled aria-label={typeof children === "string" ? `${children} (${disabledReason})` : undefined}>
          {children}
        </Button>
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
            setError(undefined)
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
          <Button type="button" size="sm" variant={variant === "destructive" ? "destructive" : "default"} autoFocus disabled={step === "sending"} onClick={() => void send()}>
            {step === "sending" ? "Working…" : "Confirm"}
          </Button>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={step === "sending"}
            onClick={() => {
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
