import { expect, mock, test } from 'claude-code/testing'

import type { Brief } from '../types'
import { PANE } from './register'

const CWD = '/repo/.worktrees/WL-9-view'
const URL = 'https://lode.example'

const rule = (rule: string, heading: string, rule_version: number, current: number, source = 'plan') => ({
  rule,
  rule_version,
  current,
  heading,
  status: 'accepted',
  source,
})

const BRIEF: Brief = {
  task: { id: 'WL-9', state: 'in_progress', title: 'Decide event visibility', assignee: 'stig' },
  branch: 'WL-9-view',
  open_blockers: [
    { id: 'WL-7', title: 'Attribute events' },
    { id: 'WL-8', title: 'Store them' },
  ],
  blocking_plans: [],
  lease: null,
  governed_by: [
    rule('WL-REQ-16', 'Event attribution', 2, 2),
    rule('WL-RULE-18', 'Event log visibility', 1, 1, 'invariant'),
    rule('WL-REQ-17', 'The event stream', 1, 2),
    rule('WL-REQ-19', 'One actor per person', 1, 1),
  ],
}

const answer = (exitCode: number, stdout = '') => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

type On = Parameters<Extract<Parameters<typeof test>[1], (...a: never[]) => unknown>>[1]

// Stands for the engine: answers the pane's read commands for one task.
function host(on: On, brief: Brief) {
  const seen = { ran: [] as string[], opened: [] as string[] }
  on('command.register', () => ({ value: { command: PANE } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.open', (_, e) => {
    seen.opened.push(e.id)

    return { value: { isPlaced: true } }
  })
  on('process.run', (_, e) => {
    const argv = e.argv.join(' ')
    seen.ran.push(argv)
    if (argv.startsWith('git config')) return answer(0, 'WL-9\n')
    if (argv === 'lode status --json') return answer(0, JSON.stringify({ worktree: CWD, project: 'WL', server_url: URL }))
    if (argv.startsWith('lode task brief')) return answer(0, JSON.stringify(brief))
    if (argv.startsWith('git rev-parse')) return answer(0)
    if (argv.startsWith('lode show')) return answer(0, `${e.argv[2]} text\n`)

    return answer(127)
  })

  return seen
}

const PROPS = {
  title: 'Worklode',
  isFocused: false,
  bodyColumns: 60,
  placement: 'dock',
  scroll: { offset: 0, bodyRows: 40 },
  view: {},
} as const

async function mounted($: Parameters<Extract<Parameters<typeof test>[1], (...a: never[]) => unknown>>[0], on: On, brief: Brief) {
  const seen = host(on, brief)
  const clock = mock.clock(on)
  await $.session.start({ cwd: CWD, surface: 'terminal', isInteractive: true })
  await clock.settle()
  const ui = await $.ui.mount({ plugin: 'lode-pane', surface: 'terminal', component: 'Pane', requestId: PANE, props: PROPS })

  return { seen, ui }
}

test('the task view draws every block and opens the pane', async ($, on) => {
  const { seen, ui } = await mounted($, on, BRIEF)

  expect(seen.opened).toEqual([PANE])
  expect((await ui.find({ type: 'Text', text: 'Decide event visibility' }))).toBeDefined()
  expect((await ui.find({ type: 'Text', text: 'in_progress · stig · no lease' }))).toBeDefined()
  for (const head of ['Blocked by', 'Governing rules', 'Rule changes (1)']) {
    expect(await ui.find({ type: 'Text', text: head }), head).toBeDefined()
  }

  const links = (await ui.findAll({ type: 'Link' })).map(l => [l.children, l.props.href])
  expect(links).toEqual(
    ['WL-9', 'WL-7', 'WL-8', 'WL-REQ-16', 'WL-RULE-18', 'WL-REQ-17', 'WL-REQ-19'].map(r => [[r], `${URL}/${r}`]),
  )

  const rows = (await ui.findAll({ type: 'Button' })).map(b => b.text)
  expect(rows).toEqual([
    'Event attribution v2',
    'Event log visibility inv',
    'The event stream v1 → v2',
    'One actor per person v1',
  ])
  expect(await ui.find({ type: 'Text', text: /▸ WL-REQ-17\s+v1 → v2/ })).toBeDefined()
  await ui.unmount()
})

test('a brief with no blockers leaves out "Blocked by"', async ($, on) => {
  const { ui } = await mounted($, on, { ...BRIEF, open_blockers: [] })

  expect(await ui.find({ type: 'Text', text: 'Governing rules' })).toBeDefined()
  expect(await ui.find({ type: 'Text', text: 'Blocked by' })).toBeUndefined()
  await ui.unmount()
})

test('selecting a rule row twice shows and hides its text', async ($, on) => {
  const { seen, ui } = await mounted($, on, BRIEF)

  await ui.press({ key: 'WL-REQ-17' })
  expect(seen.ran).toContain('lode show WL-REQ-17 --inline')
  expect(await ui.find({ type: 'Text', text: 'WL-REQ-17 text' })).toBeDefined()

  await ui.press({ key: 'WL-REQ-17' })
  expect(await ui.find({ type: 'Text', text: 'WL-REQ-17 text' })).toBeUndefined()
  await ui.unmount()
})
