import { type FormEvent, type ReactNode, useId, useState } from "react"
import type { Decision, DecisionAnswer } from "@/api/decisions"
import { actAnswered, useAimed } from "@/hooks/use-aimed"
import { useRefusal } from "@/hooks/use-refusal"
import { useSend } from "@/hooks/use-send"
import { useWritten } from "@/hooks/use-written"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { Why } from "@/components/view/why"
import { YES_NO, picksHint } from "./words"

/**
 * The form that answers one question, with the controls its kind of answer
 * takes (WL-REQ-1671). The server checks the answer again; its words show
 * above the buttons, and what was entered stays, also when the question leaves
 * the page (`useWritten`).
 */
export function AnswerForm({ decision, onSubmit, onCancel }: { decision: Decision; onSubmit: (answer: DecisionAnswer) => Promise<unknown>; onCancel: () => void }) {
  const id = useId()
  const [chosen, setChosen] = useState<string[]>([])
  const [value, setValue] = useState("")
  // Picking and writing are two answers to a question that takes either
  const [own, setOwn] = useState(false)
  const [text, setText] = useState("")
  const { sending, send } = useSend()
  const [problem, setProblem] = useState("")
  const refusal = useRefusal()
  // What is missing, or why the answer did not go through
  const error = problem || (refusal.failed && <Why error={refusal.failed} />)
  const aimed = useAimed(decision.key ?? "")
  const act = `Answer ${decision.task}/${decision.key}`
  const written = useWritten(act)

  const type = decision.response_type
  const options = decision.options ?? []
  // Someone may have taken an option away since
  const picked = chosen.filter((label) => options.some((option) => option.label === label))
  const several = type === "multi_select"
  const writes = type === "freetext" || own

  /** What is still missing, "" when the answer can be sent */
  function missing() {
    if (writes) return text.trim() ? "" : "Write an answer."
    if (type === "yes_no") return value ? "" : "Choose an answer."
    if (several) {
      const tooFew = picked.length < (decision.min_picks ?? 1)
      return tooFew || picked.length > (decision.max_picks ?? options.length) ? picksHint(decision) : ""
    }
    if (!picked.length) return "Choose an option."
    return type === "single_select_notes" && !text.trim() ? "Give a reason." : ""
  }

  function answer(): DecisionAnswer {
    if (writes) return { freetext: text }
    if (type === "yes_no") return { value }
    return type === "single_select_notes" ? { picked, notes: text } : { picked }
  }

  async function submitted(event: FormEvent) {
    event.preventDefault()
    if (sending || !aimed()) return
    refusal.clear()
    const gap = missing()
    setProblem(gap)
    if (gap) return
    await send(() => {
      const write = onSubmit(answer())
      written.sent(write)
      return refusal.attempt(act, () => write)
    })
    actAnswered()
  }

  function cancel() {
    refusal.clear()
    written.drop()
    onCancel()
  }

  function pick(label: string, on: boolean) {
    setOwn(false)
    if (!several) return setChosen([label])
    setChosen((now) => (on ? [...now, label] : now.filter((other) => other !== label)))
  }

  const box = (label: string, autoFocus: boolean) => (
    <span className="flex flex-col gap-1.5">
      <label htmlFor={`${id}-text`} className="font-medium">
        {label}
      </label>
      <Textarea id={`${id}-text`} value={text} rows={3} autoFocus={autoFocus} aria-describedby={error ? `${id}-error` : undefined} onChange={(event) => setText(event.target.value)} />
    </span>
  )

  return (
    <form
      onSubmit={(event) => void submitted(event)}
      onChange={written.onChange}
      onKeyDown={(event) => {
        if (event.key === "Escape") cancel()
      }}
      aria-busy={sending}
      className="flex w-full max-w-160 flex-col gap-3 pt-1"
    >
      {type === "freetext" ? null : (
        <fieldset className="flex min-w-0 flex-col gap-2" aria-describedby={error ? `${id}-error` : undefined}>
          <legend className="sr-only">Answer</legend>
          {several ? <p className="text-text-primary/75">{picksHint(decision)}</p> : null}
          {type === "yes_no"
            ? Object.entries(YES_NO).map(([answer, label], i) => (
                <Choice key={answer} type="radio" name={id} checked={value === answer} autoFocus={i === 0} onChange={() => setValue(answer)}>
                  {label}
                </Choice>
              ))
            : options.map((option, i) => (
                <Choice
                  key={option.label}
                  type={several ? "checkbox" : "radio"}
                  name={id}
                  checked={!own && picked.includes(option.label ?? "")}
                  autoFocus={i === 0}
                  onChange={(on) => pick(option.label ?? "", on)}
                  description={option.description}
                >
                  {option.label}
                </Choice>
              ))}
          {type === "pick_or_freetext" ? (
            <Choice type="radio" name={id} checked={own} onChange={() => setOwn(true)}>
              Something else
            </Choice>
          ) : null}
        </fieldset>
      )}
      {writes ? box("Your answer", true) : type === "single_select_notes" ? box("Reason", false) : null}
      <p className="text-13 text-text-primary/75">
        An answer cannot be changed later.
        {decision.decide?.assigns ? ` ${decision.task} is then assigned to you.` : ""}
        {decision.decide?.closes ? ` This is the last question, so it also closes ${decision.task}.` : ""}
      </p>
      {error ? (
        <p id={`${id}-error`} role="alert" className="text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]">
          {error}
        </p>
      ) : null}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" disabled={sending}>
          {sending ? "Working…" : "Record answer"}
        </Button>
        <Button type="button" variant="outline" disabled={sending} onClick={cancel}>
          Cancel
        </Button>
      </div>
    </form>
  )
}

function Choice({
  type,
  name,
  checked,
  autoFocus,
  onChange,
  description,
  children,
}: {
  type: "radio" | "checkbox"
  name: string
  checked: boolean
  autoFocus?: boolean
  onChange: (on: boolean) => void
  description?: string
  children: ReactNode
}) {
  return (
    <label className="flex cursor-pointer items-start gap-2.5">
      <input type={type} name={name} checked={checked} autoFocus={autoFocus} onChange={(event) => onChange(event.target.checked)} className="mt-0.5 size-4 shrink-0 cursor-pointer" />
      <span className="min-w-0 wrap-anywhere">
        {children}
        {description ? <span className="text-text-primary/75">: {description}</span> : null}
      </span>
    </label>
  )
}
