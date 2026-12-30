import type { Approval, ApprovalDetail } from "@/api/approvals"
import { SIGN_OFF_ROLES, oneOfRole } from "@/lib/investigation"

const KINDS: Record<string, string> = { doc: "document", pr: "pull request", task: "task", deliverable: "deliverable" }

/** An entity kind as people say it: `pr` reads "pull request" */
export function kindName(kind = "") {
  return KINDS[kind] ?? kind
}

/** An idea's dossier has no version numbers: an exact version is the event that made it, `ev42` */
const isDossier = (revision: string) => /^ev\d+$/.test(revision)
/** A deliverable's `v2` as a number */
const plain = (revision: string) => revision.replace(/^v(?=\d+$)/, "")

/** An impact review's revision names the version approved, and what it is built on that changed since */
function parts(revision = "") {
  const [, own = revision, upstream, now = ""] = /^(.+?)\+(.+)@([^@]+)$/.exec(revision) ?? []
  return { own, upstream, now }
}

/** The version under review, after the word "Version" */
export function versionName(approval: Approval) {
  const { own, upstream, now } = parts(approval.subject_revision)
  if (isDossier(own)) return `latest (${own})`
  return upstream ? `${plain(own)}, built on ${upstream}, which is now at version ${plain(now)}` : plain(own)
}

/** What an approval is about, in a sentence: its title, or its id when Worklode has no record of it */
export function subjectName(approval: Approval) {
  const name = approval.title || approval.entity_id || ""
  const { own } = parts(approval.subject_revision)
  // A commit says nothing in a sentence
  if (!own || approval.entity_kind === "pr") return name
  return isDossier(own) ? `“${name}”, the latest version` : `${name}, version ${plain(own)}`
}

/** Who an open approval waits for: a person, or anyone holding a role */
export function waitsFor(approval: Approval) {
  const role = approval.required_role ?? ""
  return approval.required_actor_name || approval.required_actor || (role in SIGN_OFF_ROLES ? oneOfRole(role) : role && `anyone in ${role}`)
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
