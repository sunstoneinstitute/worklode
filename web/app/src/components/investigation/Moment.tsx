import { formatTime, hasTime } from "@/components/view/time"
import { formatMoment } from "@/lib/investigation"

/** A time as people say it, "3 March, 14:10", in their own time zone. The exact time is on hover. */
export function Moment({ value }: { value: string | null | undefined }) {
  if (!hasTime(value)) return null
  return (
    <time dateTime={value} title={`${formatTime(value)} UTC`}>
      {formatMoment(value)}
    </time>
  )
}
