import type { Approval, ApprovalDetail } from "@/api/approvals"

const KINDS: Record<string, string> = { doc: "document", pr: "pull request", task: "task", deliverable: "deliverable" }

/** An entity kind as people say it: `pr` reads "pull request" */
export function kindName(kind = "") {
  return KINDS[kind] ?? kind
}

/** What an approval is about, in a sentence: its title, or its id when Worklode has no record of it */
export function subjectName(approval: Approval) {
  const name = approval.title || approval.entity_id || ""
  const version = approval.subject_revision
  // A commit or an impact review's pair of commits says nothing in a sentence
  return version && approval.entity_kind !== "pr" ? `${name}, version ${version}` : name
}

/** Who an open approval waits for: a person, or anyone holding a role */
export function waitsFor(approval: Approval) {
  return approval.required_actor_name || approval.required_actor || (approval.required_role ? `anyone in ${approval.required_role}` : "")
}

const SOURCES: Record<string, string> = { web: "in the web app", cli: "from the command line or an agent", github: "on GitHub" }

/** Where a decision was made, "" when nobody recorded it */
export function sourceName(detail: ApprovalDetail) {
  return SOURCES[detail.decision_source ?? ""] ?? detail.decision_source ?? ""
}

/** A server's reason as a sentence of its own: it starts with a capital and ends with a full stop */
export function asSentence(reason: string) {
  const text = reason.trim()
  return text.charAt(0).toUpperCase() + text.slice(1) + (/[.!?]$/.test(text) ? "" : ".")
}
