import { asSentence } from "./sentence"

/** A refusal on a page where the reader cannot see for themselves that nothing changed */
export function unrecorded(reason: string) {
  const said = asSentence(reason)
  return /^Nothing was /.test(said) ? said : `${said} Nothing was recorded.`
}

const MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"]

/** "3 March", and "3 March 2025" once the year is over */
function day(t: Date, now: Date) {
  return `${t.getDate()} ${MONTHS[t.getMonth()]}${t.getFullYear() === now.getFullYear() ? "" : ` ${t.getFullYear()}`}`
}

/** A date without a time, `2026-03-03`, as "3 March" */
export function formatDay(value: string, now = new Date()) {
  const t = new Date(`${value.slice(0, 10)}T12:00:00`)
  return Number.isNaN(t.getTime()) ? value : day(t, now)
}
