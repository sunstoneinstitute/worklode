import type { Approval, ApprovalDetail } from "@/api/approvals"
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

/** A task has no version of its own, so a decision on one is about how it stood at a moment */
export function isMoment(version = "") {
  return /^\d{4}-\d\d-\d\dT/.test(version)
}

/**
 * The version an approval is about. An impact review is about two: the one
 * decided before, and the pull request that moved on since, with its commit
 * (ImpactRevision in internal/store/approvals.go).
 */
export function versionOf({ review_kind, subject_revision: whole = "" }: { review_kind?: string; subject_revision?: string }) {
  const [, version, pull, commit] = (review_kind === "impact" && /^(.*?)\+(.+)@(.+)$/.exec(whole)) || [whole, whole]
  return { version, pull, commit }
}

/** What an approval is about, in a sentence: its title, or its ref when Worklode has no record of it */
export function subjectName(approval: Approval) {
  const name = approval.title || approval.entity_ref || ""
  const { version } = versionOf(approval)
  // A commit says nothing in a sentence
  if (!version || approval.entity_kind === "pr") return name
  return isMoment(version) ? `${name}, as it was on ${formatTime(version)}` : `${name}, version ${version}`
}

/** Who an open approval waits for: a person, anyone holding a role, or a document's owner when it names neither (WL-REQ-1765) */
export function waitsFor(approval: Approval) {
  if (approval.required_actor || approval.required_role) return approval.required_actor_name || approval.required_actor || `anyone in ${approval.required_role}`
  return approval.review_kind === "impact" ? "" : (approval.doc?.owner?.name ?? "")
}

const SOURCES: Record<string, string> = { web: "in the web app", cli: "from the command line or an agent", github: "on GitHub" }

/** Where a decision was made, "" when nobody recorded it */
export function sourceName(detail: ApprovalDetail) {
  return SOURCES[detail.decision_source ?? ""] ?? detail.decision_source ?? ""
}
