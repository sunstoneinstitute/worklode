import type { Approval, ApprovalDetail } from "@/api/approvals"
import { SIGN_OFF_ROLES, oneOfRole } from "@/lib/investigation"
import { laneName } from "@/lib/signoffs"
import { formatTime } from "@/components/view/time"

const KINDS: Record<string, string> = { doc: "document", pr: "pull request", task: "task", deliverable: "deliverable" }

/** An entity kind as people say it: `pr` reads "pull request" */
export function kindName(kind = "") {
  return KINDS[kind] ?? kind
}

/** Whether an approval's lane says more than who it waits for: a document's reviewer is a lane of their own (WL-REQ-170) */
export function hasLane(approval: { lane?: string; required_actor?: string | null }) {
  return !!approval.lane && approval.lane !== approval.required_actor
}

/** Whether somebody asked for this sign-off without naming it. The first on an entity has no lane, like a pull request's own review, which nobody asked for. */
export function isUnnamed(approval: Approval) {
  return !laneName(approval.lane) && (!!approval.lane || (!!approval.created_by && approval.created_by !== "worklode"))
}

/** A task has no version of its own, so a decision on one is about how it stood at a moment */
export function isMoment(version = "") {
  return /^\d{4}-\d\d-\d\dT/.test(version)
}

/** An idea's dossier has no version numbers: an exact version is the event that made it, `ev42` */
export const isDossier = (revision = "") => /^ev\d+$/.test(revision)
/** A deliverable's `v2` as a number */
export const plainVersion = (revision: string) => revision.replace(/^v(?=\d+$)/, "")

/**
 * The version an approval is about. An impact review is about two: the one
 * decided before, and what that is built on, which has moved on since: a pull
 * request at a commit, or a deliverable at a version (ImpactRevision in
 * internal/store/approvals.go).
 */
export function versionOf({ review_kind, subject_revision: whole = "" }: { review_kind?: string; subject_revision?: string }) {
  const [, version, upstream, now = ""] = (review_kind === "impact" && /^(.*?)\+(.+)@(.+)$/.exec(whole)) || [whole, whole]
  return { version, upstream, now }
}

/** What an approval is about, in a sentence: its title, or its ref when Worklode has no record of it */
export function subjectName(approval: Approval) {
  const name = approval.title || approval.entity_ref || ""
  const { version } = versionOf(approval)
  // A commit says nothing in a sentence
  if (!version || approval.entity_kind === "pr") return name
  if (isDossier(version)) return `“${name}”, the latest version`
  return isMoment(version) ? `${name}, as it was on ${formatTime(version)}` : `${name}, version ${plainVersion(version)}`
}

/** Who an open approval waits for: a person, anyone holding a role, or a document's owner when it names neither (WL-REQ-1765) */
export function waitsFor(approval: Approval) {
  const role = approval.required_role ?? ""
  if (approval.required_actor || role) return approval.required_actor_name || approval.required_actor || (role in SIGN_OFF_ROLES ? oneOfRole(role) : `anyone in ${role}`)
  return approval.review_kind === "impact" ? "" : (approval.doc?.owner?.name ?? "")
}

const SOURCES: Record<string, string> = { web: "in the web app", cli: "from the command line or an agent", github: "on GitHub" }

/** Where a decision was made, "" when nobody recorded it */
export function sourceName(detail: ApprovalDetail) {
  return SOURCES[detail.decision_source ?? ""] ?? detail.decision_source ?? ""
}
