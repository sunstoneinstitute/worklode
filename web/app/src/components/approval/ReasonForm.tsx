import { type FormEvent, useId, useState } from "react"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { ActProblem, PROBLEM_TEXT } from "@/components/view/act-problem"
import { useKeptRefusal } from "@/components/view/kept-refusal"
import { actAnswered, useAimed } from "@/hooks/use-aimed"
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
  const { acting, refused } = useKeptRefusal(error)
  const aimed = useAimed(label)

  async function send(event: FormEvent) {
    event.preventDefault()
    if (sending || !aimed()) return
    setSending(true)
    setError(undefined)
    acting()
    try {
      await onSubmit(text)
      setTyped(undefined)
    } catch (e) {
      setError(e instanceof Error ? e : new Error())
      refused(e)
    }
    actAnswered()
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
        <p id={`${id}-error`} role="alert" className={PROBLEM_TEXT}>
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
