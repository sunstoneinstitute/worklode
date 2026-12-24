import { expect, mock, test } from 'claude-code/testing'

import type { Brief, GovernedRule } from '../types'
import { applyPrompt } from './change'
import { PANE } from './register'

const CWD = '/repo/.worktrees/WL-9-view'

const rule = (rule: string, heading: string, rule_version: number, current: number, status = 'accepted'): GovernedRule => ({
  rule,
  rule_version,
  current,
  heading,
  status,
  source: 'plan',
})

const CHANGED = rule('WL-REQ-17', 'The event stream', 1, 2)
const GONE: GovernedRule = { ...rule('WL-REQ-20', 'Picking work', 1, 1, 'withdrawn'), resolves_to: ['WL-REQ-21'] }

const BRIEF: Brief = {
  task: { id: 'WL-9', state: 'in_progress', title: 'Decide event visibility' },
  branch: 'WL-9-view',
  open_blockers: [],
  blocking_plans: [],
  lease: null,
  governed_by: [
    rule('WL-REQ-16', 'Event attribution', 2, 2),
    CHANGED,
    GONE,
  ],
}

const DIFF = 'WL-REQ-17  v1 → v2\n\nThe [-project event stream,-] {+event stream,+}'

const answer = (exitCode: number, stdout = '') => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

type Args = Parameters<Extract<Parameters<typeof test>[1], (...a: never[]) => unknown>>

// Stands for the engine: answers the pane's read commands for one task and
// records every command and prompt fill.
async function mounted($: Args[0], on: Args[1]) {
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
    if (argv.startsWith('git config')) return answer(0, 'WL-9\n')
    if (argv === 'lode status --json') return answer(0, JSON.stringify({ worktree: CWD, project: 'WL' }))
    if (argv.startsWith('lode task brief')) return answer(0, JSON.stringify(BRIEF))
    if (argv.startsWith('git rev-parse')) return answer(0)
    if (argv.startsWith('lode diff')) return answer(0, `${DIFF}\n`)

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

test('the rule-change list sits at the bottom of the pane', async ($, on) => {
  const { ui } = await mounted($, on)

  const texts = (await ui.findAll({ type: 'Text' })).map(t => t.text)
  expect(texts.indexOf('Rule changes (2)')).toBeGreaterThan(texts.indexOf('WL-9 in_progress'))
  const keys = (await ui.findAll({ type: 'Button' })).map(b => b.key)
  expect(keys.slice(-2)).toEqual(['ref-WL-REQ-17', 'ref-WL-REQ-20'])
  await ui.unmount()
})

test('a rule change shows its diff; Apply only fills the prompt; Back returns', async ($, on) => {
  const { seen, ui } = await mounted($, on)

  await ui.press({ key: 'ref-WL-REQ-17' })
  await ui.press({ key: 'act-show' })
  expect(seen.ran).toContain('lode diff WL-REQ-17 --from 1 --to 2')
  expect(await ui.find({ type: 'Text', text: 'The [-project event stream,-]' })).toBeDefined()
  expect(await ui.find({ type: 'Text', text: 'Rule changes (2)' })).toBeUndefined()

  const ran = seen.ran.length
  await ui.press({ key: 'apply' })
  expect(seen.filled).toEqual([applyPrompt('WL-9', CHANGED)])
  expect(seen.ran.length).toBe(ran)

  await ui.press({ key: 'back' })
  expect(await ui.find({ type: 'Text', text: 'Rule changes (2)' })).toBeDefined()
  expect(await ui.find({ type: 'Text', text: 'The [-project event stream,-]' })).toBeUndefined()
  await ui.unmount()
})

test('a withdrawn rule shows its withdrawal instead of a diff', async ($, on) => {
  const { seen, ui } = await mounted($, on)

  await ui.press({ key: 'ref-WL-REQ-20' })
  await ui.press({ key: 'act-show' })
  expect(seen.ran.some(c => c.startsWith('lode diff'))).toBe(false)
  expect(await ui.find({ type: 'Text', text: 'WL-REQ-20 was withdrawn. It resolves to WL-REQ-21.' })).toBeDefined()

  await ui.press({ key: 'apply' })
  expect(seen.filled).toEqual([applyPrompt('WL-9', GONE)])

  await ui.press({ key: 'back' })
  expect(await ui.find({ type: 'Text', text: 'Rule changes (2)' })).toBeDefined()
  await ui.unmount()
})

test('the Apply prompt names the rule, both versions and the task', () => {
  const text = applyPrompt('WL-9', CHANGED)
  for (const part of ['WL-REQ-17', 'v1', 'v2', 'WL-9', "governing link"]) expect(text).toContain(part)

  const gone = applyPrompt('WL-9', GONE)
  for (const part of ['WL-REQ-20', 'v1', 'withdrawn', 'WL-REQ-21', 'WL-9', 'governing link']) expect(gone).toContain(part)
})
