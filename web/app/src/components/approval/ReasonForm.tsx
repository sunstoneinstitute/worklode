import { type FormEvent, useId, useState } from "react"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { ActProblem } from "@/components/view/act-problem"
import { asSentence } from "@/lib/sentence"

/**
 * A few words that go with an act: why changes are needed, what a change
 * means here. The server says when they are missing or refused; its words
 * show under the box, and what was typed stays.
 */
export function ReasonForm({
  label,
  submit,
  initial = "",
  autoFocus,
  onSubmit,
  onCancel,
}: {
  label: string
  /** The submit button's words */
  submit: string
  initial?: string
  autoFocus?: boolean
  onSubmit: (text: string) => Promise<unknown>
  onCancel?: () => void
}) {
  const id = useId()
  // Until something is typed the box follows `initial`; what was typed stays
  const [typed, setTyped] = useState<string>()
  const text = typed ?? initial
  const [sending, setSending] = useState(false)
  const [error, setError] = useState<Error>()

  async function send(event: FormEvent) {
    event.preventDefault()
    if (sending) return
    setSending(true)
    setError(undefined)
    try {
      await onSubmit(text)
      setTyped(undefined)
    } catch (e) {
      setError(e instanceof Error ? e : new Error())
    }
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
        aria-invalid={error ? true : undefined}
        aria-describedby={error ? `${id}-error` : undefined}
        onChange={(event) => setTyped(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "Escape") onCancel?.()
        }}
      />
      {error ? (
        <p id={`${id}-error`} role="alert" className="text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]">
          <ActProblem error={error} words={asSentence} />
        </p>
      ) : null}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" disabled={sending}>
          {sending ? "Working…" : submit}
        </Button>
        {onCancel ? (
          <Button type="button" variant="outline" disabled={sending} onClick={onCancel}>
            Cancel
          </Button>
        ) : null}
      </div>
    </form>
  )
}
