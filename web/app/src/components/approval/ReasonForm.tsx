import { type FormEvent, useId, useState } from "react"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { useRefusal } from "@/hooks/use-refusal"

/**
 * A few words that go with an act: why changes are needed, what a change
 * means here. The server says when they are missing or refused; its words
 * show under the box, and what was typed stays.
 */
export function ReasonForm({
  label,
  submit,
  act = submit,
  initial = "",
  autoFocus,
  onSubmit,
  onCancel,
}: {
  label: string
  /** The submit button's words */
  submit: string
  /** The act named in full, for a refusal that outlives the form */
  act?: string
  initial?: string
  autoFocus?: boolean
  onSubmit: (text: string) => Promise<unknown>
  onCancel?: () => void
}) {
  const id = useId()
  const [text, setText] = useState(initial)
  const [sending, setSending] = useState(false)
  const { reason: error, attempt, clear } = useRefusal()

  function cancel() {
    if (!onCancel) return
    clear()
    onCancel()
  }

  async function send(event: FormEvent) {
    event.preventDefault()
    if (sending) return
    setSending(true)
    await attempt(act, () => onSubmit(text))
    setSending(false)
  }

  return (
    <form onSubmit={(event) => void send(event)} aria-busy={sending} className="flex w-full flex-col gap-2 text-left sm:w-100">
      <label htmlFor={id} className="font-medium">
        {label}
      </label>
      <Textarea
        id={id}
        value={text}
        rows={3}
        autoFocus={autoFocus}
        aria-invalid={error !== "" || undefined}
        aria-describedby={error ? `${id}-error` : undefined}
        onChange={(event) => setText(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "Escape") cancel()
        }}
      />
      {error ? (
        <p id={`${id}-error`} role="alert" className="text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]">
          {error}
        </p>
      ) : null}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" disabled={sending}>
          {sending ? "Working…" : submit}
        </Button>
        {onCancel ? (
          <Button type="button" variant="outline" disabled={sending} onClick={cancel}>
            Cancel
          </Button>
        ) : null}
      </div>
    </form>
  )
}
