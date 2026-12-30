import { useEffect, useRef } from "react"
import { SearchIcon } from "@/components/icons"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"

// A Select has no empty value, so "no filter" needs a name
const ANY = "*"

/**
 * One filter of a list, usually kept in the URL. `all` words the choice that
 * filters nothing. A value the options do not name still shows, as itself.
 */
export function FilterSelect({
  label,
  all,
  options,
  value,
  onChange,
}: {
  label: string
  all: string
  options: readonly { value: string; label: string }[]
  value: string | undefined
  onChange: (value: string | undefined) => void
}) {
  const known = !value || options.some((option) => option.value === value)
  return (
    <Select value={value || ANY} onValueChange={(next) => onChange(next === ANY ? undefined : next)}>
      <SelectTrigger aria-label={label} className="max-w-full">
        <SelectValue />
      </SelectTrigger>
      <SelectContent position="popper">
        <SelectItem value={ANY}>{all}</SelectItem>
        {(known ? options : [...options, { value, label: value }]).map((option) => (
          <SelectItem key={option.value} value={option.value}>
            {option.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}

/** A list's search box. The page owns the text, usually in the URL. */
export function SearchBox({ label, value = "", onChange }: { label: string; value?: string; onChange: (value: string | undefined) => void }) {
  // The input keeps its own text, so typing never waits for the URL to come
  // back; a change made anywhere else (Back, a link) replaces it.
  const input = useRef<HTMLInputElement>(null)
  useEffect(() => {
    const el = input.current
    if (el && el !== document.activeElement) el.value = value
  }, [value])
  return (
    <div className="relative w-full sm:w-64">
      <SearchIcon size={18} className="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-text-primary/60" />
      <Input
        ref={input}
        type="search"
        aria-label={label}
        placeholder={label}
        defaultValue={value}
        onChange={(event) => onChange(event.target.value || undefined)}
        className="pl-8.5"
      />
    </div>
  )
}
