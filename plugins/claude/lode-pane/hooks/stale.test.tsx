import { expect, mock, test } from 'claude-code/testing'

import type { Brief } from '../types'
import { PANE } from './register'
import { cleanUpPrompt, staleReason } from './stale'

const CWD = '/repo/.worktrees/WL-1451-claim'

const brief = (state: string): Brief => ({
  task: { id: 'WL-1451', state, title: 'Claim honours the assignee' },
  branch: 'WL-1451-claim',
  open_blockers: [],
  lease: null,
  governed_by: [],
})

const answer = (exitCode: number, stdout = '') => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

type Args = Parameters<Extract<Parameters<typeof test>[1], (...a: never[]) => unknown>>

// Stands for the engine: answers the pane's read commands for one task and
// records every command and prompt fill.
async function mounted($: Args[0], on: Args[1], b: Brief, branchExists: boolean) {
  const seen = { ran: [] as string[], filled: [] as string[] }
  on('command.register', () => ({ value: { command: PANE } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.open', () => ({ value: { isPlaced: true } }))
  on('prompt.fill', (_, e) => {
    seen.filled.push(e.text)

    return { isFilled: true, text: e.text, cursor: e.text.length }
  })
  on('process.run', (_, e) => {
    const argv = e.argv.join(' ')
    seen.ran.push(argv)
    if (argv.startsWith('git config')) return answer(0, 'WL-1451\n')
    if (argv === 'lode status --json') return answer(0, JSON.stringify({ worktree: CWD, project: 'WL' }))
    if (argv.startsWith('lode task brief')) return answer(0, JSON.stringify(b))
    if (argv.startsWith('git rev-parse')) return answer(branchExists ? 0 : 128)

    return answer(127)
  })
  const clock = mock.clock(on)
  await $.session.start({ cwd: CWD, surface: 'terminal', isInteractive: true })
  await clock.settle()
  const ui = await $.ui.mount({
    plugin: 'lode-pane',
    surface: 'terminal',
    component: 'Pane',
    requestId: PANE,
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

const cases: [string, Brief, boolean, string][] = [
  ['a merged task', brief('merged'), true, 'The task is finished.'],
  ['an in_progress task whose branch is gone', brief('in_progress'), false, "The task's branch is gone."],
]

for (const [name, b, branchExists, reason] of cases) {
  test(`${name} draws the stale view, and Clean up only fills the prompt`, async ($, on) => {
    const { seen, ui } = await mounted($, on, b, branchExists)

    expect(await ui.find({ type: 'Text', text: 'Claim honours the assignee' })).toBeDefined()
    expect(await ui.find({ type: 'Text', text: `${b.task.state} · this worktree is stale` })).toBeDefined()
    expect(await ui.find({ type: 'Text', text: new RegExp(`^${reason}`) })).toBeDefined()

    const ran = seen.ran.length
    await ui.press({ key: 'clean-up' })
    expect(seen.filled).toEqual([cleanUpPrompt('WL-1451', CWD)])
    expect(seen.ran.length).toBe(ran)
    await ui.unmount()
  })
}

test('an in_progress task with its branch draws no stale view', async ($, on) => {
  const { ui } = await mounted($, on, brief('in_progress'), true)

  expect(await ui.find({ type: 'Button', key: 'clean-up' })).toBeUndefined()
  await ui.unmount()
})

test('staleReason names a closed state before a missing branch', () => {
  const table: [Brief | null, string][] = [
    [brief('merged'), 'The task is finished.'],
    [brief('deployed_prod'), 'The task is finished.'],
    [brief('abandoned'), 'The task is finished.'],
    [brief('in_progress'), "The task's branch is gone."],
    [null, "The task's branch is gone."],
  ]
  for (const [b, want] of table) expect(staleReason(b), b?.task.state).toBe(want)
})

test('the Clean up prompt asks for every step', () => {
  const text = cleanUpPrompt('WL-1451', CWD)
  for (const part of ['WL-1451', CWD, 'uncommitted or unpushed work', 'remove the worktree', 'main checkout']) {
    expect(text).toContain(part)
  }
})
