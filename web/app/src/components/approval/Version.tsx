import { formatTime } from "@/components/view/time"
import { isMoment } from "./words"

/** The version a decision is about: a number or a commit as it is, a task's moment as a readable time with the exact one on hover */
export function Version({ value }: { value?: string }) {
  if (!value) return <span className="text-text-primary/75">not chosen yet</span>
  if (!isMoment(value)) return <span className="font-mono text-13 wrap-anywhere">{value}</span>
  return (
    <time dateTime={value} title={value} className="whitespace-nowrap">
      {formatTime(value)}
    </time>
  )
}
