import { formatTime } from "@/components/view/time"
import { isMoment, versionOf } from "./words"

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

// As GitHub names a commit
const short = (version: string) => (/^[0-9a-f]{40}$/.test(version) ? version.slice(0, 7) : version)

/** The version an approval is about, in words. An impact review names the pull request that moved on too, with the whole of what is stored on hover. */
export function SubjectVersion({ approval }: { approval: Parameters<typeof versionOf>[0] }) {
  const { version, pull, commit } = versionOf(approval)
  if (!pull) return <Version value={version} />
  return (
    <span title={approval.subject_revision}>
      <Version value={short(version)} /> with {pull} at <Version value={short(commit)} />
    </span>
  )
}
