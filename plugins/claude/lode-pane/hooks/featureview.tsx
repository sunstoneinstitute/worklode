import type { EngineInterface, RenderInput } from 'claude-code'

import type { Brief, Entity, ProgressPlan, ProgressSpec, ProgressTask } from '../types'
import { planReason } from './actions'
import { refURL, URGENCY } from './model'

// The feature view (WL-REQ-1935): each focus spec as a tree of its plans and
// their open tasks. Every stall reason comes from the spec read, never
// derived here (WL-REQ-1962).

/** The widest a row is drawn: WL-REQ-1935's widest example row. */
export const WIDTH = 39

/** A ref a row draws, and its stall reason: what its actions menu reads (WL-REQ-1964). */
export type Ref = { entity: Entity; reason: string }

/** One run of a row's text, coloured on its own; a `ref` part is the row's link. */
export type Part = { text: string; color?: string; dim?: boolean; bold?: boolean; ref?: Ref }
export type Row = Part[]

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

// A plan's open tasks, less the session's task `self`, which the task line shows.
const open = (p: ProgressPlan, self = ''): ProgressTask[] =>
  (p.tasks ?? []).filter(t => t.class !== 'landed' && t.id !== self)

const urgent = (p: ProgressPlan, self: string): boolean =>
  open(p, self).some(t => t.stall === 'your_turn' || t.stall === 'failing')

// Unknown reasons, and none, sort last.
const rank = (t: ProgressTask): number => {
  const i = URGENCY.indexOf(t.stall ?? '')

  return i < 0 ? URGENCY.length : i
}

// your_turn says what awaits by the read's turn, and "your turn" without one.
const TURN: Record<string, string> = { approval: 'your review', decision: 'your decision' }

const reasonWords = (t: ProgressTask): string => {
  if (t.stall === 'your_turn') return TURN[t.turn ?? ''] ?? word(t.stall)
  if (t.stall !== 'blocked') return word(t.stall ?? '')

  return t.blocked_by ? `after ${short(t.blocked_by)}` : 'blocked'
}

/** A plan's open tasks per reason, in order of urgency: `2 idle · 1 after`. */
export const reasonCounts = (p: ProgressPlan, self = ''): string =>
  URGENCY.map(r => [r, open(p, self).filter(t => t.stall === r).length] as const)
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

/** A task's link: its plan, PR, blocking task and turn go to its menu. */
export const taskRef = (t: ProgressTask, plan?: string): Ref => ({
  entity: { kind: 'task', ref: t.id, plan, pr: t.pr, prURL: t.pr_url, blocker: t.blocked_by, turn: t.turn },
  reason: t.stall ?? '',
})

// The reason column starts at 26, as in WL-REQ-1935's example. A task with
// an open PR shows its number in place of its title.
const taskRow = (t: ProgressTask, plan: string): Row => {
  const lead = `    ${t.id} `

  return [
    { text: '    ' },
    { text: t.id, ref: taskRef(t, plan) },
    { text: ` ${pad(t.pr ? `#${t.pr}` : t.title, Math.max(1, 25 - lead.length))} ` },
    { text: reasonWords(t), color: COLOR[t.stall ?? ''] ?? 'gray' },
  ]
}

const planRow = (p: ProgressPlan, hidden: boolean, actor: string, self: string): Row => {
  const squares = (p.tasks ?? []).map(t =>
    t.class === 'landed' ? { text: '■', color: 'green' } : { text: '□', color: COLOR[t.stall ?? ''] ?? 'gray' },
  )
  const tail = [p.blocked_by?.length ? `after ${short(p.blocked_by[0])}` : '', hidden ? reasonCounts(p, self) : '']
    .filter(Boolean)
    .join(' · ')

  return [
    { text: '  ' },
    { text: short(p.ref), ref: { entity: { kind: 'plan', ref: p.ref }, reason: planReason(p, actor) } },
    { text: ' ' },
    ...squares, ...(tail ? [{ text: ` ${tail}`, dim: true }] : [])]
}

// One spec's rows. A plan in `hidden` shows its reason counts in place of its task rows.
const specRows = (s: ProgressSpec, hidden: Set<ProgressPlan>, actor: string, self: string): Row[] => {
  const rows: Row[] = [
    [
      { text: '━ ', bold: true },
      { text: s.ref, bold: true, ref: { entity: { kind: 'spec', ref: s.ref }, reason: '' } },
      { text: ` ${s.title}`, bold: true },
    ],
  ]
  for (const p of s.plans ?? []) {
    rows.push(planRow(p, hidden.has(p), actor, self))
    if (!hidden.has(p)) rows.push(...open(p, self).sort((a, b) => rank(a) - rank(b)).map(t => taskRow(t, p.ref)))
  }
  // Each section is a requirement; one an older server names no rule for is linked by its anchor.
  const unplanned = (s.sections ?? []).filter(x => x.state === 'unplanned').map(x => x.rule || `${s.ref}#${x.anchor}`)
  const n = unplanned.length
  if (n) {
    const entity: Entity = { kind: 'section', ref: unplanned[0]!, rules: unplanned }
    rows.push([{ text: '  ' }, { text: `${n} requirement${n > 1 ? 's' : ''} unplanned`, dim: true, ref: { entity, reason: 'unplanned' } }])
  }

  return rows
}

/**
 * The rows to draw in `rows` lines. It drops, in order and each from the
 * last: other specs, the task rows of plans with no your_turn or failing
 * task, then the remaining task rows. Headings and plan rows always stay.
 * `self` is the session's task, which no plan lists.
 */
export const layout = (specs: ProgressSpec[], rows: number, others: ProgressSpec[] = [], actor = '', self = ''): Row[] => {
  const hidden = new Set<ProgressPlan>()
  let kept = others.length
  const draw = () => [...specs, ...others.slice(0, kept)].flatMap(s => specRows(s, hidden, actor, self))
  while (kept > 0 && draw().length > rows) kept--
  const plans = specs.flatMap(s => s.plans ?? []).filter(p => open(p, self).length > 0).reverse()
  for (const p of [...plans.filter(p => !urgent(p, self)), ...plans.filter(p => urgent(p, self))]) {
    if (draw().length <= rows) break
    hidden.add(p)
  }

  return draw()
}

// The PR's run-board line without its number: "queued for merge" reads "queued".
const prState = (position: string): string => position.replace(/ for merge$| on PR #\d+$/, '').replace(/^PR #\d+ /, '')

/** The task line: the task's id as its link, its state, then the PR and its state when the reads list one. */
export const taskLine = (brief: Brief, specs: ProgressSpec[]): Row => {
  const found = specs
    .flatMap(s => s.plans ?? [])
    .flatMap(p => (p.tasks ?? []).map(t => [t, p.ref] as const))
    .find(([t]) => t.id === brief.task.id)
  const [t, plan] = found ?? []
  const pr = t?.pr ? ` · #${t.pr} ${prState(t.position)}` : ''
  const ref: Ref = t ? taskRef(t, plan) : { entity: { kind: 'task', ref: brief.task.id }, reason: '' }

  return [{ text: brief.task.id, ref }, { text: ` ${brief.task.state}${pr}` }]
}

/**
 * One row. Its ref is a markdown link in fullscreen, whose press opens the
 * ref's menu (WL-REQ-1964); elsewhere the row is a Button the person selects
 * and presses enter on. `key` addresses the Button, by default `ref-<ref>`.
 */
export function rowView(
  $: EngineInterface,
  e: RenderInput<'Pane'>,
  row: Row,
  serverURL: string,
  choose: (r: Ref) => unknown,
  key?: string,
) {
  const { Box, Button, Markdown, Text } = $.ui.resolve(e)
  const text = (p: Part) => (
    <Text color={p.color} dimColor={p.dim} bold={p.bold}>
      {p.text}
    </Text>
  )
  const ref = row.find(p => p.ref)?.ref
  if (!ref) return <Text>{row.map(text)}</Text>
  const id = key ?? `ref-${ref.entity.ref}`
  const href = refURL(serverURL, ref.entity.ref)
  if (e.viewport?.isFullscreen && href) {
    return (
      <Box flexDirection="row">
        {row.map(p =>
          p.ref ? <Markdown key={id} text={`[${p.text}](${href})`} onLinkPress={() => choose(ref)} /> : text(p),
        )}
      </Box>
    )
  }

  return (
    <Button key={id} plain onPress={() => choose(ref)}>
      <Text>{row.map(text)}</Text>
    </Button>
  )
}

export function featureView(
  $: EngineInterface,
  e: RenderInput<'Pane'>,
  rows: Row[],
  width: number,
  serverURL: string,
  choose: (r: Ref) => unknown,
) {
  const { Box } = $.ui.resolve(e)

  return <Box flexDirection="column">{rows.map(r => rowView($, e, fitRow(r, width), serverURL, choose))}</Box>
}
