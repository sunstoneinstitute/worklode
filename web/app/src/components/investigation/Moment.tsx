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

/** "the version of 3 March, 14:10", with the exact id beside it for whoever has to quote it */
export function DossierVersion({ at, id }: { at: string; id: string }) {
  return (
    <span>
      {at ? (
        <>
          the version of <Moment value={at} />
        </>
      ) : (
        "an earlier version"
      )}{" "}
      <span className="font-mono text-xs text-text-primary/65">{id}</span>
    </span>
  )
}
