import { cn } from "cn"
import { formatTime } from "@/components/view/time"
import { isMoment, plainVersion } from "./words"

/** The version a decision is about: a number, a commit or words as they are, a task's moment as a readable time with the exact one on hover */
export function Version({ value }: { value?: string }) {
  if (!value) return <span className="text-text-primary/75">not chosen yet</span>
  if (isMoment(value))
    return (
      <time dateTime={value} title={value} className="whitespace-nowrap">
        {formatTime(value)}
      </time>
    )
  return <span className={cn("wrap-anywhere", !/\s/.test(value) && "font-mono text-13")}>{plainVersion(value)}</span>
}
