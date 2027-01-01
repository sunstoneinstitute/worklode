import { cn } from "cn"
import { formatTime } from "@/components/view/time"
import { isDossier, isMoment, plainVersion, versionOf } from "./words"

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

// As GitHub names a commit
const short = (version: string) => (/^[0-9a-f]{40}$/.test(version) ? version.slice(0, 7) : version)

/**
 * The version an approval is about, in words. An impact review names what
 * moved on too, with the whole of what is stored on hover. An idea's dossier is
 * always decided in its latest version, until the decision is made.
 */
export function SubjectVersion({ approval }: { approval: Parameters<typeof versionOf>[0] & { state?: string } }) {
  const { version, upstream, now } = versionOf(approval)
  if (!upstream) return <Version value={isDossier(version) && approval.state === "awaiting" ? `latest (${version})` : version} />
  return (
    <span title={approval.subject_revision} className="wrap-anywhere">
      <Version value={short(version)} />
      {/* `acme/pipeline#12` is a pull request, which moves by commits */}
      {/#\d+$/.test(upstream) ? (
        <>
          {" "}
          with {upstream} at <Version value={short(now)} />
        </>
      ) : (
        <>
          , built on {upstream}, which is now at version <Version value={now} />
        </>
      )}
    </span>
  )
}
