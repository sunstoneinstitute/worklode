function pad(n: number) {
  return String(n).padStart(2, "0")
}

/** `2006-01-02 15:04` in UTC, the one way every page writes a time */
export function formatTime(value: string) {
  const t = new Date(value)
  if (Number.isNaN(t.getTime())) return value
  return `${t.getUTCFullYear()}-${pad(t.getUTCMonth() + 1)}-${pad(t.getUTCDate())} ${pad(t.getUTCHours())}:${pad(t.getUTCMinutes())}`
}

/** How long ago, in the coarsest unit that stays legible: just now, 5m ago, 3h ago, 12d ago */
export function formatAge(value: string, now = Date.now()) {
  const minutes = Math.floor((now - Date.parse(value)) / 60_000)
  if (Number.isNaN(minutes)) return value
  if (minutes < 1) return "just now"
  if (minutes < 60) return `${minutes}m ago`
  if (minutes < 24 * 60) return `${Math.floor(minutes / 60)}h ago`
  return `${Math.floor(minutes / (24 * 60))}d ago`
}

/** The server's zero time and an absent one both mean "not set" */
export function hasTime(value: string | null | undefined): value is string {
  return !!value && !value.startsWith("0001-01-01")
}

/**
 * A timestamp, its age, or its time of day alone (`clock`, for a row already
 * under its day), with the full time on hover. Renders nothing when unset.
 */
export function Time({ value, age = false, clock = false }: { value: string | null | undefined; age?: boolean; clock?: boolean }) {
  if (!hasTime(value)) return null
  const full = `${formatTime(value)} UTC`
  return (
    <time dateTime={value} title={full} className="whitespace-nowrap">
      {age ? formatAge(value) : clock ? formatTime(value).slice(11) : formatTime(value)}
    </time>
  )
}
