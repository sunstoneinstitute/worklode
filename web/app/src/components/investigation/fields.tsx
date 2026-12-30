import { type FormEvent, type ReactNode, type Ref, useId, useImperativeHandle, useRef } from "react"
import { cn } from "cn"
import { HttpError, useCrew } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { FORM_INPUT, FORM_SELECT_TRIGGER, FORM_TEXTAREA } from "@/components/ui/form-fields"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Textarea } from "@/components/ui/textarea"
import { sentence } from "@/lib/investigation"

// The form parts of an investigation's acts: each field says what it is for,
// and what is wrong with it, to screen readers too.

/** Red enough to notice and dark enough to read, in both themes */
export const PROBLEM_TEXT = "text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]"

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
        className={FORM_INPUT}
      />
    </FieldFrame>
  )
}

export function TextArea({ value, onChange, rows = 3, ...field }: FieldProps & { value: string; onChange: (value: string) => void; rows?: number }) {
  const id = useId()
  return (
    <FieldFrame id={id} {...field}>
      <Textarea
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
      error={props.error ?? (crew.isError ? "Couldn't load the list of people. Reload the page to try again." : undefined)}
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
            className="flex cursor-pointer items-start gap-3 rounded-card border border-divider-line/40 px-4 py-3 transition-colors hover:border-primary has-checked:border-primary has-checked:bg-secondary has-focus-visible:ring-3 has-focus-visible:ring-ring/50 dark:hover:border-highlight dark:has-checked:border-highlight"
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

/** The refusal's messages by field, for a form whose fields are named like the server's */
export function serverErrors(error: Error | null): Record<string, string> {
  return (error instanceof HttpError && error.fields) || {}
}

/** Why an act was refused, in the server's own words */
export function Refused({ error, nothingRecorded = true }: { error: Error | null | undefined; nothingRecorded?: boolean }) {
  if (!error) return null
  return (
    <p role="alert" className={PROBLEM_TEXT}>
      {sentence(error.message || "The request was refused")}
      {nothingRecorded ? " Nothing was recorded." : null}
    </p>
  )
}

/**
 * One act as a form: its fields, its button, and the refusal beside it.
 * `onSubmit` checks the fields first; the first invalid field takes the focus.
 */
export function ActForm({
  label,
  submit,
  pending,
  disabled = false,
  error,
  onSubmit,
  extra,
  children,
  ref,
}: {
  /** Names the form for screen readers */
  label: string
  submit: string
  pending: boolean
  disabled?: boolean
  error?: Error | null
  onSubmit: () => void
  /** More buttons beside the main one */
  extra?: ReactNode
  children: ReactNode
  ref?: Ref<{ focusProblem: () => void }>
}) {
  const form = useRef<HTMLFormElement>(null)
  const focusProblem = () => {
    // After the errors have rendered
    requestAnimationFrame(() => form.current?.querySelector<HTMLElement>("[aria-invalid=true], fieldset[aria-describedby] input")?.focus())
  }
  useImperativeHandle(ref, () => ({ focusProblem }))
  return (
    <form
      ref={form}
      aria-label={label}
      noValidate
      onSubmit={(event: FormEvent) => {
        event.preventDefault()
        if (pending || disabled) return
        onSubmit()
        focusProblem()
      }}
      className="flex min-w-0 flex-col gap-4"
    >
      {children}
      <Refused error={error} />
      <div className="flex flex-wrap items-center gap-2.5">
        <Button type="submit" disabled={pending || disabled} className="px-4">
          {pending ? "Working…" : submit}
        </Button>
        {extra}
      </div>
    </form>
  )
}
