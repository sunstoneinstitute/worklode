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

// What a menu row does, in one string: its label, then what it fills or does.
const row = (a: Action): string => {
  const what = a.do === 'fill' ? a.text : a.do === 'select' ? `select ${a.ref}` : a.do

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
    task({ pr: 1163 }),
    'your_turn',
    ['* Review the PR: Review PR #1163 for WL-1629.', 'Open the PR: open'],
  ],
  [
    'task, your_turn (decision)',
    task(),
    'your_turn',
    ['* Answer the decision: Show me the open decision on WL-1629 and help me answer it.', 'Open: open'],
  ],
  [
    'task, failing',
    task({ pr: 1164 }),
    'failing',
    ['* Fix the checks: Investigate the failing checks on PR #1164 for WL-1629 and fix them.', 'Open the PR: open'],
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
    { kind: "section", ref: "X-SPEC-1#sec-2", sections: ["X-SPEC-1#sec-2", "X-SPEC-1#sec-3"] },
    'unplanned',
    ["* Plan it: Write a plan covering the rules of X-SPEC-1#sec-2, X-SPEC-1#sec-3.", "Open: open"],
  ],
  ['spec', { kind: 'spec', ref: 'WL-SPEC-90' }, '', ['* Pin it: pin', 'Open: open']],
  ['spec, pinned', { kind: 'spec', ref: 'WL-SPEC-90', pinned: true }, '', ['* Unpin it: unpin', 'Open: open']],
  ['rule', { kind: 'rule', ref: 'WL-REQ-17' }, '', ['* Show its text: show', 'Open: open']],
]

test('menuFor returns the catalogue row, recommended first', () => {
  for (const [name, entity, reason, want] of CATALOGUE) expect(menuFor(entity, reason).map(row), name).toEqual(want)
})

test('a task without its plan or blocker keeps the rest of its row', () => {
  expect(menuFor(task({ plan: undefined }), 'idle').map(row)).toEqual(['Work it here: /lode:next WL-1629'])
  expect(menuFor(task(), 'blocked').map(row)).toEqual(['Open: open'])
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
