import type { ReviewHead, ReviewPull, ReviewRound } from "@/api/changereview"
import type { ReviewThread } from "@/api/queries"
import { type DiffFile, type DiffRow, isGenerated, lineCount } from "./diff"

// The rules of the change review page, without React.

/** A pull request the way GitHub writes it, without the owner */
export const pullName = (p: ReviewHead) => `${p.repo?.split("/").at(-1)}#${p.number}`
export const pullKey = (p: ReviewHead) => `${p.repo}#${p.number}`
export const shortSha = (sha: string | undefined) => (sha ?? "").slice(0, 7)

const sameHead = (a: ReviewHead, b: ReviewHead) =>
  a.repo === b.repo && a.number === b.number && a.head_sha === b.head_sha && a.base_ref === b.base_ref

/** Whether every one of `pulls` is in `heads`, at the same commit and base branch. A merged one drops out. */
export const covers = (heads: ReviewHead[] | undefined, pulls: ReviewHead[]) => pulls.every((p) => (heads ?? []).some((h) => sameHead(h, p)))

/** The heads a verdict names: what the server compares, and nothing else */
export const headsOf = (pulls: ReviewPull[]): ReviewHead[] =>
  pulls.map(({ repo, number, head_sha, base_ref }) => ({ repo, number, head_sha, base_ref }))

/** The verdict an actor has on the commits shown, the latest one */
export const verdictOf = (rounds: ReviewRound[], actor: string | undefined, pulls: ReviewPull[]) =>
  rounds.findLast((r) => r.actor === actor && r.verdict && covers(r.heads, pulls))?.verdict

/** Open threads by what they ask, and the settled ones */
export function sortThreads(threads: ReviewThread[]) {
  const open = threads.filter((t) => t.status === "open")
  return {
    blocking: open.filter((t) => t.intent === "change_request"),
    questions: open.filter((t) => t.intent === "question"),
    notes: open.filter((t) => t.intent !== "change_request" && t.intent !== "question"),
    settled: threads.filter((t) => t.status !== "open"),
  }
}

/** A line of a pull request's diff, as a comment names it */
export type LineTarget = { pull: string; repo: string; path: string; side: "additions" | "deletions"; line: number; text: string }

/** The side and number a row anchors by, or null for a row no comment can go on. The server refuses a blank line. */
export function rowLine(row: DiffRow | undefined): Pick<LineTarget, "side" | "line" | "text"> | null {
  if (!row || row.kind === "hunk" || row.kind === "remark" || row.text === "") return null
  return row.kind === "deletion"
    ? { side: "deletions", line: row.old, text: row.text }
    : { side: "additions", line: row.new, text: row.text }
}

/** The nearest row a comment can go on from `at`, `at` itself first; `step` limits it to one direction */
export function commentRow(rows: DiffRow[], at: number, step?: 1 | -1): number | null {
  if (step) {
    for (let i = at + step; i >= 0 && i < rows.length; i += step) if (rowLine(rows[i])) return i
    return null
  }
  for (let d = 0; d < rows.length; d++) {
    if (rowLine(rows[at - d])) return at - d
    if (rowLine(rows[at + d])) return at + d
  }
  return null
}

/** A row's number on one side, or undefined when it is not on that side */
function numberOn(row: DiffRow, side: string | undefined): number | undefined {
  if (row.kind === "hunk" || row.kind === "remark") return undefined
  if (side === "deletions") return row.kind === "addition" ? undefined : row.old
  return row.kind === "deletion" ? undefined : row.new
}

/**
 * The row an anchor points at. Commits may have come since the thread was
 * opened, so its text decides: the numbered line while it still reads the
 * same, else the one line that does. Null when no line or several do.
 */
export function findRow(file: DiffFile, anchor: { side?: string; line?: number; text?: string }): number | null {
  const text = anchor.text?.trim() ?? ""
  const same: number[] = []
  for (const [i, row] of file.rows.entries()) {
    const line = numberOn(row, anchor.side)
    if (line === undefined || (text && row.text.trim() !== text)) continue
    if (line === anchor.line) return i
    if (text) same.push(i)
  }
  return same.length === 1 ? same[0] : null
}

/** Where a thread shows: its file, and its row unless the line is not in the diff */
export type Place = { pull: string; path: string; row: number | null }

/**
 * Places each thread in the diffs. An anchor names a repository and no pull
 * request, so among those that touch the file the first with the line wins.
 */
export function placeThreads(threads: ReviewThread[], pulls: { key: string; repo?: string; files: DiffFile[] }[]): Map<number, Place> {
  const places = new Map<number, Place>()
  for (const t of threads) {
    const a = t.anchor ?? {}
    const found = pulls.flatMap((p) => {
      const file = p.repo === a.repo ? p.files.find((f) => f.path === a.path || f.oldPath === a.path) : undefined
      return file ? [{ pull: p.key, path: file.path, row: findRow(file, { side: a.side, line: a.line, text: a.anchor_text }) }] : []
    })
    const place = found.find((p) => p.row !== null) ?? found[0]
    if (place) places.set(t.id ?? 0, place)
  }
  return places
}

/** Above this many lines a file starts collapsed */
const LONG_FILE = 400

/** Why a file starts collapsed, or "" when it starts open */
export function collapsedReason(file: DiffFile): string {
  if (isGenerated(file)) return "Generated"
  return lineCount(file) > LONG_FILE ? "Large" : ""
}
