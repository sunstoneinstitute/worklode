import { type FormEvent, useId, useRef, useState } from "react"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { Why } from "@/components/view/why"
import { useRefusal } from "@/hooks/use-refusal"

/**
 * A few words that go with an act: why changes are needed, what a change
 * means here. The server says when they are missing or refused; its words
 * show under the box, and what was typed stays, in the corner of the window when
 * the form leaves the page. `initial` is the text already
 * stored, which the page shows above the form. The box follows it until someone
 * types in it.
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
  const box = useRef<HTMLTextAreaElement>(null)
  const [text, setText] = useState(initial)
  /** The stored text that the one in the box started from */
  const [from, setFrom] = useState(initial)
  const [stored, setStored] = useState(initial)
  const [sending, setSending] = useState(false)
  const { failed, attempt, drop } = useRefusal({ act, words: text === from ? "" : text })

  function start(over: string) {
    setText(over)
    setFrom(over)
  }

  if (initial !== stored) {
    setStored(initial)
    if (text === from) start(initial)
  }
  const overtaken = !sending && stored !== from && text !== from && text !== stored

  function cancel() {
    if (!onCancel) return
    drop()
    onCancel()
  }

  async function send(event: FormEvent) {
    event.preventDefault()
    if (sending) return
    setSending(true)
    await attempt(act, async () => {
      await onSubmit(text)
      setFrom(text)
    })
    setSending(false)
  }

  return (
    <form onSubmit={(event) => void send(event)} aria-busy={sending} className="flex w-full flex-col gap-2 text-left sm:w-100">
      <label htmlFor={id} className="font-medium">
        {label}
      </label>
      <Textarea
        ref={box}
        id={id}
        value={text}
        rows={3}
        readOnly={sending}
        autoFocus={autoFocus}
        aria-invalid={failed !== null || undefined}
        aria-describedby={failed ? `${id}-error` : undefined}
        onChange={(event) => setText(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "Escape") cancel()
        }}
      />
      {failed ? (
        <p id={`${id}-error`} role="alert" className="text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]">
          <Why error={failed} />
        </p>
      ) : null}
      <div role="status" className="flex flex-col items-start gap-2 empty:hidden">
        {overtaken ? (
          <>
            <p>This was changed while you were writing. The new text is above. Saving yours replaces it.</p>
            <Button
              type="button"
              variant="outline"
              onClick={() => {
                start(stored)
                box.current?.focus()
              }}
            >
              Use the new text instead
            </Button>
          </>
        ) : null}
      </div>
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
