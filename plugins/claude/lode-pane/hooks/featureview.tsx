import type { EngineInterface, RenderInput } from 'claude-code'

import type { Brief, ProgressPlan, ProgressSpec, ProgressTask } from '../types'

// The feature view (WL-REQ-1935): each focus spec as a tree of its plans and
// their open tasks. Every stall reason comes from the spec read, never
// derived here (WL-REQ-1962).

/** The widest a row is drawn (WL-PLAN-180). */
export const WIDTH = 38

/** One run of a row's text, coloured on its own. */
export type Part = { text: string; color?: string; dim?: boolean; bold?: boolean }
export type Row = Part[]

// WL-REQ-1935's order of urgency.
const URGENCY = ['your_turn', 'failing', 'idle', 'machine', 'working', 'blocked']

// WL-REQ-1962's colours. Landed is green; unstarted with no reason is grey.
const COLOR: Record<string, string> = {
  your_turn: 'blue',
  failing: 'red',
  blocked: 'gray',
  machine: 'yellow',
  working: 'yellow',
  idle: 'red',
}

const WORDS: Record<string, string> = { your_turn: 'your turn', blocked: 'after' }
const word = (reason: string): string => WORDS[reason] ?? reason.replace(/_/g, ' ')

// A ref without its project key: WL-PLAN-175 reads PLAN-175.
const short = (ref: string): string => ref.replace(/^[A-Z][A-Z0-9]*-/, '')

const open = (p: ProgressPlan): ProgressTask[] => (p.tasks ?? []).filter(t => t.class !== 'landed')

const urgent = (p: ProgressPlan): boolean => open(p).some(t => t.stall === 'your_turn' || t.stall === 'failing')

// Unknown reasons, and none, sort last.
const rank = (t: ProgressTask): number => {
  const i = URGENCY.indexOf(t.stall ?? '')

  return i < 0 ? URGENCY.length : i
}

const reasonWords = (t: ProgressTask): string => {
  if (t.stall !== 'blocked') return word(t.stall ?? '')

  return t.blocked_by ? `after ${short(t.blocked_by)}` : 'blocked'
}

/** A plan's open tasks per reason, in order of urgency: `2 idle · 1 after`. */
export const reasonCounts = (p: ProgressPlan): string =>
  URGENCY.map(r => [r, open(p).filter(t => t.stall === r).length] as const)
    .filter(([, n]) => n > 0)
    .map(([r, n]) => `${n} ${word(r)}`)
    .join(' · ')

const pad = (s: string, w: number): string => fit(s, w).padEnd(w)

const fit = (s: string, w: number): string => (s.length > w ? `${s.slice(0, Math.max(0, w - 1))}…` : s)

/** A row cut to `width` columns, its last one `…` when cut. */
export const fitRow = (row: Row, width: number): Row => {
  if (rowText(row).length <= width) return row
  const out: Row = []
  let left = width - 1
  for (const p of row) {
    if (left <= 0) break
    out.push({ ...p, text: p.text.slice(0, left) })
    left -= out[out.length - 1].text.length
  }
  out[out.length - 1].text += '…'

  return out
}

export const rowText = (row: Row): string => row.map(p => p.text).join('')

// The reason column starts at 26, as in WL-REQ-1935's example.
const taskRow = (t: ProgressTask): Row => {
  const lead = `    ${t.id} `

  return [
    { text: `${lead}${pad(t.title, Math.max(1, 25 - lead.length))} ` },
    { text: reasonWords(t), color: COLOR[t.stall ?? ''] ?? 'gray' },
  ]
}

const planRow = (p: ProgressPlan, hidden: boolean): Row => {
  const squares = (p.tasks ?? []).map(t =>
    t.class === 'landed' ? { text: '■', color: 'green' } : { text: '□', color: COLOR[t.stall ?? ''] ?? 'gray' },
  )
  const tail = [p.blocked_by?.length ? `after ${short(p.blocked_by[0])}` : '', hidden ? reasonCounts(p) : '']
    .filter(Boolean)
    .join(' · ')

  return [{ text: `  ${short(p.ref)} ` }, ...squares, ...(tail ? [{ text: ` ${tail}`, dim: true }] : [])]
}

// One spec's rows. A plan in `hidden` shows its reason counts in place of its task rows.
const specRows = (s: ProgressSpec, hidden: Set<ProgressPlan>): Row[] => {
  const rows: Row[] = [[{ text: `━ ${s.ref} ${s.title}`, bold: true }]]
  for (const p of s.plans ?? []) {
    rows.push(planRow(p, hidden.has(p)))
    if (!hidden.has(p)) rows.push(...[...open(p)].sort((a, b) => rank(a) - rank(b)).map(taskRow))
  }
  const n = (s.sections ?? []).filter(x => x.state === 'unplanned').length
  if (n) rows.push([{ text: `  ${n} section${n > 1 ? 's' : ''} unplanned`, dim: true }])

  return rows
}

/**
 * The rows to draw in `rows` lines. It drops, in order and each from the
 * last: other specs, the task rows of plans with no your_turn or failing
 * task, then the remaining task rows. Headings and plan rows always stay.
 */
export const layout = (specs: ProgressSpec[], rows: number, others: ProgressSpec[] = []): Row[] => {
  const hidden = new Set<ProgressPlan>()
  let kept = others.length
  const draw = () => [...specs, ...others.slice(0, kept)].flatMap(s => specRows(s, hidden))
  while (kept > 0 && draw().length > rows) kept--
  const plans = specs.flatMap(s => s.plans ?? []).filter(p => open(p).length > 0).reverse()
  for (const p of [...plans.filter(p => !urgent(p)), ...plans.filter(urgent)]) {
    if (draw().length <= rows) break
    hidden.add(p)
  }

  return draw()
}

// The PR's run-board line without its number: "queued for merge" reads "queued".
const prState = (position: string): string => position.replace(/ for merge$| on PR #\d+$/, '').replace(/^PR #\d+ /, '')

/** The task line after its id: state, then the PR and its state when the reads list one. */
export const taskLine = (brief: Brief, specs: ProgressSpec[]): string => {
  const t = specs
    .flatMap(s => s.plans ?? [])
    .flatMap(p => p.tasks ?? [])
    .find(t => t.id === brief.task.id)
  const pr = t?.pr ? ` · #${t.pr} ${prState(t.position)}` : ''

  return `${brief.task.state}${pr}`
}

export function featureView(
  $: EngineInterface,
  e: RenderInput<'Pane'>,
  rows: Row[],
  width: number,
) {
  const { Box, Text } = $.ui.resolve(e)

  return (
    <Box flexDirection="column">
      {rows.map(r => (
        <Text>
          {fitRow(r, width).map(p => (
            <Text color={p.color} dimColor={p.dim} bold={p.bold}>
              {p.text}
            </Text>
          ))}
        </Text>
      ))}
    </Box>
  )
}
