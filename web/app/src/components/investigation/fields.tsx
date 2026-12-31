import { type FormEvent, type ReactNode, type Ref, useContext, useId, useImperativeHandle, useRef } from "react"
import { cn } from "cn"
import { useCrew } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { FORM_INPUT, FORM_SELECT_TRIGGER, FORM_TEXTAREA } from "@/components/ui/form-fields"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Textarea } from "@/components/ui/textarea"
import { PROBLEM_TEXT } from "@/components/view/why"
import { focusMain } from "@/components/view/main"
import { Refusal } from "@/components/view/refusal"
import { actAnswered, useAimed } from "@/hooks/use-aimed"
import { useRefusal } from "@/hooks/use-refusal"
import { useSend } from "@/hooks/use-send"
import { HoldPlace, usePaused, useWritten } from "@/hooks/use-written"
import { watchFocus } from "@/lib/focus"
import { unrecorded } from "@/lib/investigation"

// The form parts of an investigation's acts: each field says what it is for,
// and what is wrong with it, to screen readers too.

interface FieldProps {
  label: string
  /** What to write here, under the label */
  hint?: ReactNode
  error?: string
  className?: string
}

function FieldFrame({ id, label, hint, error, className, children }: FieldProps & { id: string; children: ReactNode }) {
  return (
    <div className={cn("flex min-w-0 flex-col gap-1.5", className)}>
      <Label htmlFor={id} className="text-sm font-medium">
        {label}
      </Label>
      {hint ? (
        <p id={`${id}-hint`} className="text-13 text-text-primary/75">
          {hint}
        </p>
      ) : null}
      {children}
      {error ? (
        <p id={`${id}-error`} className={`text-13 ${PROBLEM_TEXT}`}>
          {error}
        </p>
      ) : null}
    </div>
  )
}

function describedBy(id: string, { hint, error }: FieldProps) {
  return [hint && `${id}-hint`, error && `${id}-error`].filter(Boolean).join(" ") || undefined
}

export function TextField({
  value,
  onChange,
  type = "text",
  min,
  placeholder,
  ...field
}: FieldProps & { value: string; onChange: (value: string) => void; type?: "text" | "date" | "url"; min?: string; placeholder?: string }) {
  const id = useId()
  return (
    <FieldFrame id={id} {...field}>
      <Input
        id={id}
        type={type}
        value={value}
        min={min}
        placeholder={placeholder}
        onChange={(e) => onChange(e.target.value)}
        aria-invalid={field.error ? true : undefined}
        aria-describedby={describedBy(id, field)}
        className={cn(FORM_INPUT, type === "date" && "dark:scheme-dark")}
      />
    </FieldFrame>
  )
}

export function TextArea({ value, onChange, rows = 3, ref, ...field }: FieldProps & { value: string; onChange: (value: string) => void; rows?: number; ref?: Ref<HTMLTextAreaElement> }) {
  const id = useId()
  return (
    <FieldFrame id={id} {...field}>
      <Textarea
        ref={ref}
        id={id}
        rows={rows}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-invalid={field.error ? true : undefined}
        aria-describedby={describedBy(id, field)}
        className={FORM_TEXTAREA}
      />
    </FieldFrame>
  )
}

export function SelectField({
  value,
  onChange,
  options,
  placeholder,
  ...field
}: FieldProps & { value: string; onChange: (value: string) => void; options: { value: string; label: string }[]; placeholder?: string }) {
  const id = useId()
  return (
    <FieldFrame id={id} {...field}>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id={id} aria-invalid={field.error ? true : undefined} aria-describedby={describedBy(id, field)} className={FORM_SELECT_TRIGGER}>
          <SelectValue placeholder={placeholder} />
        </SelectTrigger>
        <SelectContent>
          {options.map((o) => (
            <SelectItem key={o.value} value={o.value}>
              {o.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </FieldFrame>
  )
}

/** Someone on the instance's roster, by name */
export function PersonField({ except = [], ...props }: Omit<Parameters<typeof SelectField>[0], "options"> & { except?: string[] }) {
  const crew = useCrew()
  const options = (crew.data ?? [])
    .filter((c) => c.actor && !except.includes(c.actor))
    .map((c) => ({ value: c.actor ?? "", label: c.display_name || (c.actor ?? "") }))
    .sort((a, b) => a.label.localeCompare(b.label))
  return (
    <SelectField
      placeholder={crew.isPending ? "Loading people…" : "Pick a person"}
      {...props}
      error={props.error ?? (crew.isError && !crew.data ? "Couldn't load the list of people. Reload the page to try again." : undefined)}
      options={options}
    />
  )
}

export interface Choice {
  value: string
  label: string
  /** What picking it does */
  detail: string
}

/** One question with a few answers, each saying what it does */
export function Choices({
  legend,
  options,
  value,
  onChange,
  error,
}: {
  legend: string
  options: Choice[]
  value: string
  onChange: (value: string) => void
  error?: string
}) {
  const id = useId()
  return (
    <fieldset aria-describedby={error ? `${id}-error` : undefined} className="flex min-w-0 flex-col gap-2">
      <legend className="mb-2 text-base font-medium">{legend}</legend>
      <div className="grid gap-2 md:grid-cols-2">
        {options.map((o) => (
          <label
            key={o.value}
            className="flex cursor-pointer items-start gap-3 rounded-card border border-divider-line/40 px-4 py-3 transition-colors hover:border-primary has-checked:border-primary has-checked:bg-secondary has-focus-visible:ring-3 has-focus-visible:ring-ring/80 dark:hover:border-highlight dark:has-checked:border-highlight"
          >
            <input
              type="radio"
              name={id}
              value={o.value}
              checked={value === o.value}
              onChange={() => onChange(o.value)}
              className="mt-1 size-4 shrink-0 accent-primary outline-none dark:accent-highlight"
            />
            <span className="min-w-0">
              <span className="block font-medium">{o.label}</span>
              <span className="block text-13 text-text-primary/75">{o.detail}</span>
            </span>
          </label>
        ))}
      </div>
      {error ? (
        <p id={`${id}-error`} className={`text-13 ${PROBLEM_TEXT}`}>
          {error}
        </p>
      ) : null}
    </fieldset>
  )
}

export interface ActFormHandle {
  /** Takes an act that another button of the form stands for, as the main button takes `onSubmit` */
  take: (act: () => Promise<unknown> | undefined) => void
}

/**
 * One act as a form: its fields, its button, and the refusal beside it.
 * `onSubmit` checks the fields first; the first invalid field takes the focus.
 * It returns the act's promise (`perform`), whose refusal shows here,
 * or nothing when a field stopped it. The form sends one act at a time, and
 * takes no click that was meant for the act before (`useAimed`): so `label` has
 * to name this act and no other.
 *
 * What is written in it is never lost to somebody else's act (`useWritten`):
 * inside a `More` whose act is not possible any more the form waits, and says
 * why; when it leaves the page the words stay behind.
 */
export function ActForm({
  label,
  submit,
  pending,
  paused = "",
  saidElsewhere = false,
  onSubmit,
  onCancel,
  extra,
  act,
  children,
  ref,
}: {
  /** Names the act, for screen readers too */
  label: string
  submit?: string
  /** An act that shares this one's mutation is running */
  pending: boolean
  /** Why the act has to wait; what is written stays */
  paused?: string
  /** The page says why this was refused in another place */
  saidElsewhere?: boolean
  onSubmit: () => Promise<unknown> | undefined
  /** Closes the form without its act, and what was written with it */
  onCancel?: () => void
  /** More buttons beside the main one */
  extra?: ReactNode
  /** Replaces the main button, for an act that asks before it is taken */
  act?: ReactNode
  children: ReactNode
  ref?: Ref<ActFormHandle>
}) {
  const form = useRef<HTMLFormElement>(null)
  const focusProblem = () => {
    const free = watchFocus()
    // After the errors have rendered
    requestAnimationFrame(() => free() && form.current?.querySelector<HTMLElement>("[aria-invalid=true], fieldset[aria-describedby] input")?.focus())
  }
  const refusal = useRefusal()
  const { sending, send } = useSend()
  const busy = pending || sending
  const why = usePaused(paused, busy)
  const aimed = useAimed(label, !why)
  const written = useWritten(label)
  const hold = useContext(HoldPlace)
  const take = (start: () => Promise<unknown> | undefined) => {
    if (busy || why || !aimed()) return
    refusal.clear()
    const act = start()
    if (act) {
      const going = refusal.attempt(label, () => act)
      written.sent(going)
      void send(() => going).then(actAnswered)
    }
    focusProblem()
  }
  useImperativeHandle(ref, () => ({ take }))
  return (
    <form
      ref={form}
      aria-label={label}
      noValidate
      onSubmit={(event: FormEvent) => {
        event.preventDefault()
        take(onSubmit)
      }}
      onChange={written.onChange}
      className="flex min-w-0 flex-col gap-4"
    >
      {children}
      {why ? (
        <p role="status" className="font-medium">
          {why}
        </p>
      ) : null}
      {refusal.failed && !saidElsewhere ? <Refusal error={refusal.failed} words={unrecorded} /> : null}
      <div className="flex flex-wrap items-center gap-2.5">
        {act ?? (
          // A disabled button loses the focus, and a refusal would leave it nowhere
          <Button type="submit" disabled={why !== ""} aria-disabled={busy || undefined} className="px-4 aria-disabled:opacity-50">
            {busy ? "Working…" : submit}
          </Button>
        )}
        {extra}
        {onCancel ? (
          <Button
            type="button"
            variant="outline"
            className="px-4"
            onClick={() => {
              written.drop()
              onCancel()
            }}
          >
            Cancel
          </Button>
        ) : null}
        {hold?.gone && !busy ? (
          <Button
            type="button"
            variant="outline"
            className="px-4"
            onClick={() => {
              written.drop()
              focusMain()
            }}
          >
            Discard what you wrote
          </Button>
        ) : null}
      </div>
    </form>
  )
}
