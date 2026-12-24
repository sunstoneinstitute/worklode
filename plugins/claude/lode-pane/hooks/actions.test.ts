import { expect, test } from 'claude-code/testing'

import type { Entity, ProgressPlan } from '../types'
import { menuFor, planReason } from './actions'
import type { Action } from './actions'

const task = (more: Partial<Extract<Entity, { kind: 'task' }>> = {}): Entity => ({
  kind: 'task',
  ref: 'WL-1629',
  plan: 'WL-PLAN-176',
  ...more,
})

const PR = 'https://github.com/org/repo/pull/'

// What a menu row does, in one string: its label, then what it fills or does.
const row = (a: Action): string => {
  const what = a.do === 'fill' ? a.text : a.do === 'select' ? `select ${a.ref}` : a.do === 'open' && a.href ? `open ${a.href}` : a.do

  return `${a.recommended ? '* ' : ''}${a.label}: ${what}`
}

// One row per WL-REQ-1964 catalogue entry.
const CATALOGUE: [string, Entity, string, string[]][] = [
  [
    'task, idle',
    task(),
    'idle',
    ['* Start a loop on PLAN-176: /lode:start-agent-loop WL-PLAN-176', 'Work it here: /lode:next WL-1629'],
  ],
  [
    'task, your_turn (review)',
    task({ pr: 1163, prURL: `${PR}1163`, turn: 'approval' }),
    'your_turn',
    ['* Review the PR: Review PR #1163 for WL-1629.', `Open the PR: open ${PR}1163`],
  ],
  [
    'task, your_turn (decision)',
    task({ pr: 1163, prURL: `${PR}1163`, turn: 'decision' }),
    'your_turn',
    ['* Answer the decision: Show me the open decision on WL-1629 and help me answer it.', 'Open: open'],
  ],
  [
    'task, failing',
    task({ pr: 1164, prURL: `${PR}1164` }),
    'failing',
    ['* Fix the checks: Investigate the failing checks on PR #1164 for WL-1629 and fix them.', `Open the PR: open ${PR}1164`],
  ],
  ['task, blocked', task({ blocker: 'WL-1626' }), 'blocked', ['* Show the blocker: select WL-1626', 'Open: open']],
  ['task, working', task(), 'working', ['Open: open']],
  ['task, machine', task(), 'machine', ['Open: open']],
  [
    'plan, accept',
    { kind: 'plan', ref: 'WL-PLAN-180' },
    'accept',
    ['* Accept it: Run `lode doc accept WL-PLAN-180`.', 'Open: open'],
  ],
  [
    'plan with idle tasks',
    { kind: 'plan', ref: 'WL-PLAN-176' },
    'idle',
    ['* Start a loop: /lode:start-agent-loop WL-PLAN-176', 'Open: open'],
  ],
  [
    'section, unplanned',
    { kind: 'section', ref: 'WL-REQ-1936', rules: ['WL-REQ-1936', 'WL-REQ-1937'] },
    'unplanned',
    ['* Plan it: Write a plan covering WL-REQ-1936, WL-REQ-1937.', 'Open: open'],
  ],
  ['spec', { kind: 'spec', ref: 'WL-SPEC-90' }, '', ['* Pin it: pin', 'Open: open']],
  ['spec, pinned', { kind: 'spec', ref: 'WL-SPEC-90', pinned: true }, '', ['* Unpin it: unpin', 'Open: open']],
  ['rule', { kind: 'rule', ref: 'WL-REQ-17' }, '', ['* Show its text: show', 'Open: open']],
]

test('menuFor returns the catalogue row, recommended first', () => {
  for (const [name, entity, reason, want] of CATALOGUE) expect(menuFor(entity, reason).map(row), name).toEqual(want)
})

test('a task without its plan, blocker, PR or turn keeps the rest of its row', () => {
  expect(menuFor(task({ plan: undefined }), 'idle').map(row)).toEqual(['Work it here: /lode:next WL-1629'])
  expect(menuFor(task(), 'blocked').map(row)).toEqual(['Open: open'])
  // An approval on the task itself, with no PR: Open is the cockpit page.
  expect(menuFor(task({ turn: 'approval' }), 'your_turn').map(row)).toEqual(['* Review the PR: Review the PR for WL-1629.', 'Open: open'])
  expect(menuFor(task({ pr: 1164 }), 'failing').map(row)).toEqual([
    '* Fix the checks: Investigate the failing checks on PR #1164 for WL-1629 and fix them.',
    'Open: open',
  ])
  // A read without turn says neither, so the menu offers neither.
  expect(menuFor(task({ pr: 1163 }), 'your_turn').map(row)).toEqual(['Open: open'])
})

test('planReason: a draft the actor owns is accept, else idle tasks are idle', () => {
  const plan = (status: string, stall: string, owner = 'stig'): ProgressPlan => ({
    ref: 'WL-PLAN-1',
    title: '',
    status,
    owner,
    tasks: [{ id: 'WL-1', title: '', state: 'ready', class: 'unstarted', position: '', stall }],
  })
  const cases: [ProgressPlan, string][] = [
    [plan('draft', 'idle'), 'accept'],
    [plan('draft', 'idle', 'ola'), 'idle'],
    [plan('accepted', 'idle'), 'idle'],
    [plan('accepted', 'working'), ''],
  ]
  for (const [p, want] of cases) expect(planReason(p, 'stig'), `${p.status} ${p.owner}`).toBe(want)
})
