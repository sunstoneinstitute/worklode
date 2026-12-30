import { type ReactNode, useEffect, useRef, useState } from "react"
import { Button } from "@/components/ui/button"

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
 */
export function TwoStepButton({
  children,
  confirm,
  onConfirm,
  disabledReason,
  variant = "default",
}: {
  children: ReactNode
  /** The act named in full, without a question mark: "Accept WL-REQ-12 v3" */
  confirm: string
  onConfirm: () => Promise<unknown>
  disabledReason?: string
  variant?: "default" | "outline" | "destructive"
}) {
  const [step, setStep] = useState<"idle" | "armed" | "sending">("idle")
  const [error, setError] = useState("")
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
    setError("")
    try {
      await onConfirm()
    } catch (e) {
      setError(e instanceof Error && e.message ? e.message : "The request was refused.")
    }
    refocus.current = true
    setStep("idle")
  }

  if (disabledReason) {
    // The span carries the reason: a disabled button gets no pointer events
    return (
      <span title={disabledReason}>
        <Button type="button" variant={variant} disabled aria-label={typeof children === "string" ? `${children} (${disabledReason})` : undefined}>
          {children}
        </Button>
      </span>
    )
  }

  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      {step === "idle" ? (
        <Button
          ref={trigger}
          type="button"
          variant={variant}
          onClick={() => {
            setError("")
            setStep("armed")
          }}
        >
          {children}
        </Button>
      ) : (
        <span ref={box} role="group" aria-label={confirm} aria-busy={step === "sending"} className="inline-flex flex-wrap items-center gap-2 rounded-2xl bg-secondary px-3 py-1">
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
          {error}
        </span>
      ) : null}
    </span>
  )
}
