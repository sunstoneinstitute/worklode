import { expect, mock, test } from 'claude-code/testing'

import type { Brief, ProgressPlan, ProgressSpec, ProgressTask } from '../types'
import { fitRow, layout, rowText, WIDTH } from './featureview'
import { PANE } from './register'

const CWD = '/repo/.worktrees/WL-1626-task-view'
const URL = 'https://lode.example'

const landed = (id: string): ProgressTask => ({
  id,
  title: id,
  state: 'deployed_dev',
  class: 'landed',
  position: 'deployed to dev',
})
const task = (id: string, title: string, stall: string, more: Partial<ProgressTask> = {}): ProgressTask => ({
  id,
  title,
  state: 'ready',
  class: 'unstarted',
  position: 'ready',
  stall,
  ...more,
})
const plan = (ref: string, tasks: ProgressTask[], more: Partial<ProgressPlan> = {}): ProgressPlan => ({
  ref,
  title: ref,
  status: 'accepted',
  tasks,
  ...more,
})
const range = (from: number, n: number) => Array.from({ length: n }, (_, i) => landed(`WL-${from + i}`))

// WL-REQ-1935's example as `lode doc progress <spec> --json` reads.
const SPEC90: ProgressSpec = {
  ref: 'WL-SPEC-90',
  title: 'Claude Code task pane',
  sections: [
    { anchor: 'sec-2', state: 'built', rule: 'WL-REQ-1934' },
    { anchor: 'sec-9', state: 'unplanned', rule: 'WL-REQ-1939' },
    { anchor: 'sec-13', state: 'unplanned', rule: 'WL-REQ-1945' },
  ],
  plans: [
    plan('WL-PLAN-176', [
      ...range(1617, 8),
      task('WL-1626', 'task view', 'machine', {
        state: 'in_review',
        class: 'active',
        pr: 1166,
        pr_url: 'https://github.com/org/repo/pull/1166',
        position: 'queued for merge',
      }),
      task('WL-1627', 'rule changes', 'blocked', { blocked_by: 'WL-1626' }),
      task('WL-1629', 'picking', 'idle'),
      task('WL-1630', 'status line', 'idle'),
    ]),
    plan(
      'WL-PLAN-177',
      [task('WL-1633', 'live updates', 'blocked'), task('WL-1634', 'degradation', 'blocked', { blocked_by: 'WL-1633' })],
      { blocked_by: ['WL-PLAN-175'] },
    ),
  ],
  counts: null,
}
const SPEC75: ProgressSpec = {
  ref: 'WL-SPEC-75',
  title: 'Tasks and execution',
  sections: [],
  plans: [
    plan('WL-PLAN-175', [
      ...range(1520, 4),
      task('WL-1524', 'review gate', 'your_turn', { pr: 1163, pr_url: 'https://github.com/org/repo/pull/1163', turn: 'approval' }),
      task('WL-1525', 'lease sweep', 'blocked', { blocked_by: 'WL-1524' }),
      task('WL-1527', 'merge queue', 'your_turn', { pr: 1164, turn: 'decision' }),
    ]),
  ],
  counts: null,
}

// WL-REQ-1935's example tree under its task line. The session's task WL-1626
// is not listed under its plan.
const EXAMPLE = [
  '━ WL-SPEC-90 Claude Code task pane',
  '  PLAN-176 ■■■■■■■■□□□□',
  '    WL-1629 picking       idle',
  '    WL-1630 status line   idle',
  '    WL-1627 rule changes  after 1626',
  '  PLAN-177 □□ after PLAN-175',
  '    WL-1633 live updates  blocked',
  '    WL-1634 degradation   after 1633',
  '  2 requirements unplanned',
  '━ WL-SPEC-75 Tasks and execution',
  '  PLAN-175 ■■■■□□□',
  '    WL-1524 #1163         your review',
  '    WL-1527 #1164         your decision',
  '    WL-1525 lease sweep   after 1524',
]

const BRIEF: Brief = {
  task: { id: 'WL-1626', state: 'in_review', title: 'The task view', plan_doc: 632 },
  branch: 'WL-1626-task-view',
  open_blockers: [],
  blocking_plans: [],
  lease: null,
  governed_by: [],
}

const answer = (exitCode: number, stdout = '') => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

type Args = Parameters<Extract<Parameters<typeof test>[1], (...a: never[]) => unknown>>

// Stands for the engine: answers the pane's read commands for WL-1626.
async function mounted($: Args[0], on: Args[1], isFullscreen = false) {
  const seen = { ran: [] as string[], opened: [] as string[], filled: [] as string[] }
  on('prompt.fill', (_, e) => {
    seen.filled.push(e.text)

    return { isFilled: true, text: e.text, cursor: e.text.length }
  })
  on('command.register', () => ({ value: { command: PANE } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.open', (_, e) => {
    seen.opened.push(e.id)

    return { value: { isPlaced: true } }
  })
  on('process.run', (_, e) => {
    const argv = e.argv.join(' ')
    seen.ran.push(argv)
    if (argv.startsWith('git config')) return answer(0, 'WL-1626\n')
    if (argv === 'lode status --json') return answer(0, JSON.stringify({ worktree: CWD, project: 'WL', server_url: URL }))
    if (argv.startsWith('lode task brief')) return answer(0, JSON.stringify(BRIEF))
    if (argv.startsWith('git rev-parse')) return answer(0)
    if (argv === 'lode doc show 632 --json') {
      const covers = (n: number) => ({ type: 'covers', to_kind: 'spec', to_key: 'WL', to_number: n })

      return answer(0, JSON.stringify({ ref: 'WL-PLAN-176', edges: [covers(90), covers(75)] }))
    }
    if (argv === 'lode doc progress --json') return answer(0, JSON.stringify({ project: 'WL', groups: [] }))
    if (argv === 'lode doc progress WL-SPEC-90 --json') return answer(0, JSON.stringify(SPEC90))
    if (argv === 'lode doc progress WL-SPEC-75 --json') return answer(0, JSON.stringify(SPEC75))

    return answer(127)
  })
  mock.store(on, {})
  const clock = mock.clock(on)
  await $.session.start({ cwd: CWD, surface: 'terminal', isInteractive: true })
  await clock.settle()
  const ui = await $.ui.mount({
    plugin: 'lode-pane',
    surface: 'terminal',
    component: 'Pane',
    requestId: PANE,
    viewport: { columns: 200, rows: 50, isFullscreen },
    props: {
      title: 'Worklode',
      isFocused: false,
      bodyColumns: 60,
      placement: 'dock',
      scroll: { offset: 0, bodyRows: 40 },
      view: {},
    },
  })

  return { seen, ui }
}

test('the feature view draws the WL-REQ-1935 example and opens the pane', async ($, on) => {
  const { seen, ui } = await mounted($, on)

  expect(seen.opened).toEqual([PANE])
  const texts = (await ui.findAll({ type: 'Text' })).map(t => t.text)
  for (const line of ['WL-1626 in_review · #1166 queued', ...EXAMPLE]) expect(texts, line).toContain(line)
  expect(texts.filter(t => t.startsWith('    WL-1626'))).toEqual([])
  for (const gone of ['Blocked by', 'Governing rules']) expect(await ui.find({ type: 'Text', text: gone })).toBeUndefined()
  expect(onlyReads(seen.ran)).toBe(true)
  await ui.unmount()
})

// Only reads ran: every lode command the pane ran is a read (WL-RULE-1941).
const onlyReads = (ran: string[]) =>
  ran.filter(c => c.startsWith('lode')).every(c => / (status|brief|show|progress|list|event tail)( |$)/.test(c))

test('in fullscreen every ref is a link, and pressing an idle task fills a loop on its plan', async ($, on) => {
  const { seen, ui } = await mounted($, on, true)

  const md = (await ui.findAll({ type: 'Markdown' })).map(m => m.text)
  for (const link of [`[WL-1626](${URL}/WL-1626)`, `[WL-SPEC-90](${URL}/WL-SPEC-90)`, `[PLAN-176](${URL}/WL-PLAN-176)`, `[WL-1629](${URL}/WL-1629)`]) {
    expect(md, link).toContain(link)
  }
  await ui.press({ key: 'ref-WL-1629', link: { href: `${URL}/WL-1629` } })
  const menu = (await ui.findAll({ type: 'Button' })).map(b => b.text)
  expect(menu.slice(0, 2)).toEqual(['● Start a loop on PLAN-176', '  Work it here'])

  const ran = seen.ran.length
  await ui.press({ key: 'act-loop' })
  expect(seen.filled).toEqual(['/lode:start-agent-loop WL-PLAN-176'])
  expect(seen.ran.length).toBe(ran)
  expect(onlyReads(seen.ran)).toBe(true)
  // The menu closes on a choice.
  expect(await ui.find({ type: 'Button', key: 'act-loop' })).toBeUndefined()
  await ui.unmount()
})

test('outside fullscreen a ref is a button whose enter opens its menu; Back closes it', async ($, on) => {
  const { seen, ui } = await mounted($, on)

  expect(await ui.find({ type: 'Markdown' })).toBeUndefined()
  await ui.press({ key: 'ref-WL-1627' })
  expect((await ui.findAll({ type: 'Button' })).map(b => b.text)).toEqual(['● Show the blocker', 'Back'])
  const open = await ui.find({ type: 'Link' })
  expect([open?.children, open?.props.href]).toEqual([['Open'], `${URL}/WL-1627`])
  await ui.press({ key: 'back' })
  expect(await ui.find({ type: 'Button', key: 'ref-WL-1627' })).toBeDefined()
  expect(seen.filled).toEqual([])
  await ui.unmount()
})

test('a task awaiting review opens its PR, and the unplanned line plans its rules', async ($, on) => {
  const { seen, ui } = await mounted($, on)

  await ui.press({ key: 'ref-WL-1524' })
  expect((await ui.findAll({ type: 'Button' })).map(b => b.text)).toEqual(['● Review the PR', 'Back'])
  const open = await ui.find({ type: 'Link' })
  expect([open?.children, open?.props.href]).toEqual([['Open the PR'], 'https://github.com/org/repo/pull/1163'])
  await ui.press({ key: 'back' })

  await ui.press({ key: 'ref-WL-REQ-1939' })
  await ui.press({ key: 'act-plan' })
  expect(seen.filled).toEqual(['Write a plan covering WL-REQ-1939, WL-REQ-1945.'])
  expect(onlyReads(seen.ran)).toBe(true)
  await ui.unmount()
})

test('Pin writes the mod store and never lode', async ($, on) => {
  const { seen, ui } = await mounted($, on)

  await ui.press({ key: 'ref-WL-SPEC-90' })
  expect((await ui.find({ type: 'Button', key: 'act-pin' }))?.text).toBe('● Pin it')
  await ui.press({ key: 'act-pin' })
  // The menu reads the pin back from the store.
  await ui.press({ key: 'ref-WL-SPEC-90' })
  expect((await ui.find({ type: 'Button', key: 'act-pin' }))?.text).toBe('● Unpin it')
  await ui.press({ key: 'act-pin' })
  await ui.press({ key: 'ref-WL-SPEC-90' })
  expect((await ui.find({ type: 'Button', key: 'act-pin' }))?.text).toBe('● Pin it')
  expect(onlyReads(seen.ran)).toBe(true)
  await ui.unmount()
})

// A third spec outside the focus, and a calm plan after an urgent one.
const OTHER: ProgressSpec = {
  ref: 'WL-SPEC-85',
  title: 'Progress',
  sections: [],
  plans: [plan('WL-PLAN-179', [task('WL-1700', 'counts', 'idle')])],
  counts: null,
}
const WIDE75: ProgressSpec = {
  ...SPEC75,
  plans: [...SPEC75.plans!, plan('WL-PLAN-178', [1, 2, 3, 4, 5].map(i => task(`WL-180${i}`, `t${i}`, 'idle')))],
}

test('layout drops other specs, then calm plans, then the rest', () => {
  const full = EXAMPLE.concat([
    '  PLAN-178 □□□□□',
    ...[1, 2, 3, 4, 5].map(i => `    WL-180${i} t${i}            idle`),
    '━ WL-SPEC-85 Progress',
    '  PLAN-179 □',
    '    WL-1700 counts        idle',
  ])
  const at8 = [
    '━ WL-SPEC-90 Claude Code task pane',
    '  PLAN-176 ■■■■■■■■□□□□ 2 idle · 1 after',
    '  PLAN-177 □□ after PLAN-175 · 2 after',
    '  2 requirements unplanned',
    '━ WL-SPEC-75 Tasks and execution',
    '  PLAN-175 ■■■■□□□ 2 your turn · 1 after',
    '  PLAN-178 □□□□□ 5 idle',
  ]
  const cases: [number, string[]][] = [
    [40, full],
    [18, [...EXAMPLE, '  PLAN-178 □□□□□ 5 idle']],
    [8, at8],
  ]
  for (const [rows, want] of cases) {
    expect(layout([SPEC90, WIDE75], rows, [OTHER], '', 'WL-1626').map(rowText), `${rows} rows`).toEqual(want)
  }
})

test('a plan whose tasks have all landed is one green row', () => {
  const done: ProgressSpec = { ...OTHER, plans: [plan('WL-PLAN-176', range(1622, 3))] }
  const rows = layout([done], 40)

  expect(rows.map(rowText)).toEqual(['━ WL-SPEC-85 Progress', '  PLAN-176 ■■■'])
  expect(rows[1].filter(p => p.text === '■').map(p => p.color)).toEqual(['green', 'green', 'green'])
})

test('a row is cut at the pane width with …', () => {
  const row = layout([SPEC90], 3)[1]
  const cut = rowText(fitRow(row, WIDTH))

  expect([cut.length, cut]).toEqual([WIDTH, '  PLAN-176 ■■■■■■■■□□□□ 2 idle · 1 mac…'])
  expect(fitRow(row, 80)).toBe(row)
})
