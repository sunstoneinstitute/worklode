import { pageSession } from "@/api/session"
import { db } from "./db"

// The people of the example investigation, with the groups the story flow's
// sign-offs ask for. `pnpm dev` can switch between them (Persona.tsx), which is
// how one person walks an idea all the way to a closed project.

export interface Person {
  actor: string
  display_name: string
  groups: string[]
}

export const PEOPLE: Person[] = [
  { actor: "actor-1", display_name: "Sam Vik", groups: [] },
  { actor: "tomas", display_name: "Tomas Lind", groups: ["journalists"] },
  { actor: "ingerid", display_name: "Ingerid Solheim", groups: ["data-scientists"] },
  { actor: "anaya", display_name: "Anaya Rao", groups: ["science-leads"] },
  { actor: "marit", display_name: "Marit Holt", groups: ["editors", "publishers"] },
  { actor: "jonas", display_name: "Jonas Berg", groups: ["domain-experts"] },
  { actor: "liv", display_name: "Liv Dahl", groups: ["analysis-reviewers", "report-buddies", "data-scientists"] },
]

/** Puts the example people on the instance's roster */
export function seedPeople() {
  db.me.groups = []
  for (const { actor, display_name } of PEOPLE) {
    if (!db.crew.some((c) => c.actor === actor)) db.crew.push({ actor, display_name })
  }
}

/** Signs in as someone else, and the page goes on as theirs without being loaded again: that would lose the mock's data. The caller refetches. */
export function actAs(actor: string) {
  pageSession.reset()
  Object.assign(db.me, { id: actor, kind: "human", groups: PEOPLE.find((p) => p.actor === actor)?.groups ?? [] })
}

export function nameOf(actor: string) {
  return db.crew.find((c) => c.actor === actor)?.display_name || actor
}

export function me() {
  return db.me.id ?? ""
}

export function holds(role: string | null | undefined) {
  return !role || (db.me.groups ?? []).includes(role)
}
