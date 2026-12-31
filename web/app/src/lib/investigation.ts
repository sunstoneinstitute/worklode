import type { components } from "@/api/schema"

// The words an investigation is told in: the seven stages, the roles that
// sign off, and what each recorded fact means. One list, so the intake page,
// the dossier and the project path never name one thing two ways.

/** The Sunstone Way, in order. The last four are a project's own stages. */
export const SUNSTONE_WAY = [
  { value: "discovery", label: "Discovery" },
  { value: "selection", label: "Selection" },
  { value: "editorial", label: "Editorial Evaluation" },
  { value: "research", label: "Research" },
  { value: "report", label: "Report" },
  { value: "story", label: "Story" },
  { value: "distribution", label: "External Distribution" },
] as const

export type WayStage = (typeof SUNSTONE_WAY)[number]["value"]

export function stageLabel(stage: string) {
  return SUNSTONE_WAY.find((s) => s.value === stage)?.label ?? humanize(stage)
}

/** Sign-off roles are Keycloak groups; `one` completes "waiting for …" */
export const SIGN_OFF_ROLES: Record<string, { label: string; one: string }> = {
  editors: { label: "Editor", one: "an Editor" },
  "science-leads": { label: "Science Lead", one: "the Science Lead" },
  "analysis-reviewers": { label: "Analysis reviewer", one: "an Analysis reviewer" },
  "domain-experts": { label: "Domain Expert", one: "a Domain Expert" },
  "report-buddies": { label: "Report buddy", one: "a Report buddy" },
  journalists: { label: "Journalist", one: "a Journalist" },
  "data-scientists": { label: "Data Scientist", one: "a Data Scientist" },
  publishers: { label: "Publisher", one: "a Publisher" },
}

export function roleLabel(role: string) {
  return SIGN_OFF_ROLES[role]?.label ?? humanize(role)
}

export function oneOfRole(role: string) {
  return SIGN_OFF_ROLES[role]?.one ?? `someone in the ${humanize(role)} role`
}

/** The roles a person can have on a project's Crew */
export const CREW_ROLES = [
  { value: "member", label: "Member" },
  { value: "editor", label: "Editor" },
  { value: "science-lead", label: "Science Lead" },
  { value: "reporter", label: "Reporter" },
  { value: "domain-expert", label: "Domain Expert" },
  { value: "data-scientist", label: "Data Scientist" },
  { value: "engineer", label: "Engineer" },
]

export function crewRoleLabel(role: string) {
  return CREW_ROLES.find((r) => r.value === role)?.label ?? humanize(role)
}

const FACTS: Record<string, string> = {
  "idea.created": "The idea was written",
  "idea.shared": "The idea was shared",
  "idea.updated": "The pitch was edited",
  "intake.selection_started": "Selection started",
  "intake.gate_answered": "A gate was answered",
  "intake.proposal_changed": "The project plan was changed",
  "intake.parked": "The idea was parked",
  "intake.closed": "The idea was closed",
  "intake.promoted": "The project was created",
  "idea.finding_recorded": "A litmus test result or pre-research was added",
  "document.registered": "A source was added",
  "document.updated": "A source was changed",
  "document.removed": "A source was removed",
  "task.assigned": "Someone took the idea on",
  "task.unassigned": "The idea was put down",
}

/** What a recorded fact means. An unknown one is still readable, never hidden. */
export function factLabel(type: string) {
  return FACTS[type] ?? humanize(type.replaceAll(".", " "))
}

/** `domain-experts` as people read it: "Domain experts" */
function humanize(word: string) {
  return sentence(word.replaceAll(/[-_/]+/g, " "), "")
}

/** The server's plain message as a sentence: "say why" shows "Say why." */
export function sentence(message: string, end = ".") {
  const text = message.trim()
  if (!text) return ""
  // An address or an id keeps its spelling: "ada@example.org is already invited"
  const start = /^[a-z]*[^a-z\s,;:.'’-]/.test(text) ? text[0] : text[0].toUpperCase()
  return start + text.slice(1) + (/[.!?:]$/.test(text) ? "" : end)
}

/** "Ada, Bob and Eve", or with another last word: "Ada, Bob or Eve" */
export function list(names: string[], last = "and") {
  return names.length < 2 ? (names[0] ?? "") : `${names.slice(0, -1).join(", ")} ${last} ${names.at(-1)}`
}

const MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"]

/** "3 March", and "3 March 2025" once the year is over */
function day(t: Date, now: Date) {
  return `${t.getDate()} ${MONTHS[t.getMonth()]}${t.getFullYear() === now.getFullYear() ? "" : ` ${t.getFullYear()}`}`
}

/** "3 March, 14:10" in the reader's own time zone */
export function formatMoment(value: string, now = new Date()) {
  const t = new Date(value)
  if (Number.isNaN(t.getTime())) return value
  return `${day(t, now)}, ${String(t.getHours()).padStart(2, "0")}:${String(t.getMinutes()).padStart(2, "0")}`
}

/** A date without a time, `2026-03-03`, as "3 March" */
export function formatDay(value: string, now = new Date()) {
  const t = new Date(`${value.slice(0, 10)}T12:00:00`)
  return Number.isNaN(t.getTime()) ? value : day(t, now)
}

/** Today as `2026-03-03`, for a date field */
export function today(now = new Date()) {
  return `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, "0")}-${String(now.getDate()).padStart(2, "0")}`
}

export type LaunchProposal = components["schemas"]["LaunchProposal"]
export type PlanErrors = Partial<Record<keyof LaunchProposal, string>>

const KEY = /^[A-Z][A-Z0-9]{1,9}$/
const SMALL_WORDS = new Set(["the", "a", "an", "of", "in", "on", "for", "to", "and", "or", "who", "what", "which", "why", "how", "when", "where", "do", "does", "did", "can", "is", "are", "was", "were", "still", "our", "we", "every", "have", "has", "with", "from", "by", "at", "it"])

/** A short project key out of an idea's title that no project has yet */
export function suggestKey(title: string, taken: string[]) {
  const words = title
    .replaceAll("ø", "o").replaceAll("Ø", "O").replaceAll("æ", "ae").replaceAll("Æ", "AE").replaceAll("ß", "ss")
    .normalize("NFD")
    .replaceAll(/[̀-ͯ]/g, "")
    .toUpperCase()
    .split(/[^A-Z0-9]+/)
    .filter((w) => w && !SMALL_WORDS.has(w.toLowerCase()))
  const candidates = words.map((w) => w.slice(0, 8)).filter((w) => KEY.test(w))
  const free = candidates.find((key) => !taken.includes(key))
  if (free) return free
  const base = (candidates[0] ?? "IDEA").slice(0, 8)
  for (let n = 2; n < 100; n++) if (!taken.includes(`${base}${n}`)) return `${base}${n}`
  return ""
}

/** What is missing from a project plan, by field, in words that say how to fix it */
export function checkPlan(plan: LaunchProposal, takenKeys: string[]): PlanErrors {
  const errors: PlanErrors = {}
  if (!KEY.test(plan.key ?? "")) errors.key = "Use 2 to 10 capital letters and digits, starting with a letter."
  else if (takenKeys.includes(plan.key ?? "")) errors.key = `${plan.key} is already taken by another project. Pick another key.`
  if (!plan.name?.trim()) errors.name = "Give the project a name."
  if (!plan.lead) errors.lead = "Pick who leads the project."
  if (plan.crew?.some((m) => !m.actor)) errors.crew = "Pick a person on every line, or remove the empty line."
  if (!plan.review_due) errors.review_due = "Set the date the internal review should be done."
  if (!plan.publication_due) errors.publication_due = "Set the date of publication."
  else if (plan.review_due && plan.publication_due < plan.review_due) errors.publication_due = "Publication cannot come before the internal review."
  return errors
}
