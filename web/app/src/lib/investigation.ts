import type { components } from "@/api/schema"
import { asSentence } from "./sentence"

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

/** Sign-off roles are Keycloak groups; `one` completes "waiting for …" */
const SIGN_OFF_ROLES: Record<string, { label: string; one: string }> = {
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
  return asSentence(word.replaceAll(/[-_/]+/g, " "), "")
}

/** A refusal on a page where the reader cannot see for themselves that nothing changed */
export function unrecorded(reason: string) {
  const said = asSentence(reason)
  return /^Nothing was /.test(said) ? said : `${said} Nothing was recorded.`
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

export type LaunchProposal = components["schemas"]["LaunchProposal"]
