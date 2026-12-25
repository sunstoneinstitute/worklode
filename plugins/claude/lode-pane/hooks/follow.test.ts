import { type Engine, expect, mock, test } from 'claude-code/testing'

import type { Brief, ProgressSpec } from '../types'
import { type Frame, needsRefresh, type Watched } from './follow'

// The focus spec 90 (doc 90) with plan doc 9, its section rule WL-REQ-5 and the
// plan's task WL-2; the session's task WL-1 is governed by WL-REQ-6.
const SPEC: ProgressSpec = {
  doc: 90,
  ref: 'WL-SPEC-90',
  title: 'Ninety',
  sections: [{ anchor: 'sec-1', state: 'built', rule: 'WL-REQ-5' }, { anchor: 'sec-2', state: 'built' }],
  plans: [{ doc: 9, ref: 'WL-PLAN-9', title: 'p', status: 'accepted', tasks: [{ id: 'WL-2', title: 't', state: 'ready', class: 'unstarted', position: '' }] }],
  counts: [],
}

const BRIEF: Brief = {
  task: { id: 'WL-1', state: 'in_progress', title: 't' },
  branch: 'WL-1-t',
  open_blockers: [],
  blocking_plans: [],
  lease: null,
  governed_by: [{ rule: 'WL-REQ-6', rule_version: 1, current: 1, heading: '', status: 'accepted', source: 'plan' }],
}

const at = (kind: string, id: string, tasks?: string[]): Frame => ({
  id: 1,
  attribution: { kind, id, tasks: tasks?.map(id => ({ id })) },
})

const withTask: Watched = { progress: [SPEC], brief: BRIEF }
const noTask: Watched = { progress: [SPEC], brief: null }

const triggers: [string, Frame, Watched, boolean][] = [
  ['the focus spec', at('doc', '90'), noTask, true],
  ['one of its plans', at('doc', '9'), noTask, true],
  ['one of its rules', at('rule', 'WL-REQ-5'), noTask, true],
  ['a task its plan minted', at('task', 'WL-2'), noTask, true],
  ['a tasks payload naming a minted task', at('task', 'WL-8', ['WL-8', 'WL-2']), noTask, true],
  ['the session task', at('task', 'WL-1'), withTask, true],
  ['a rule the task is governed by', at('rule', 'WL-REQ-6'), withTask, true],
  ['the governed rule without a task', at('rule', 'WL-REQ-6'), noTask, false],
  ['another doc', at('doc', '91'), withTask, false],
  ['another task', at('task', 'WL-3'), withTask, false],
  ['the project', at('project', 'worklode'), withTask, false],
  ['an unattributed event', { id: 1 }, withTask, false],
]

for (const [name, event, w, want] of triggers) {
  test(`needsRefresh: ${name}`, () => {
    expect(needsRefresh(event, w)).toBe(want)
  })
}

const STAMPED = '/repo/.worktrees/WL-1-t'
const OTHER = '/repo/.worktrees/WL-4-u'
const STAMPS: Record<string, string> = { [STAMPED]: 'WL-1', [OTHER]: 'WL-4' }
const STATUS = { worktree: '', project: 'worklode', actor: 'stig' }

const answer = (exitCode: number, stdout = '') => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

type On = Parameters<Extract<Parameters<typeof test>[1], (...a: never[]) => unknown>>[1]

// A child: the frames it prints, then whether it exits (with what on stderr)
// or runs until killed.
type Child = { frames: Frame[]; exit?: string }

// Stands for the host: the session's task by directory, a pinned focus of
// WL-SPEC-90, and a stubbed `lode event tail --follow` per spawn.
function host(on: On, children: (n: number) => Child) {
  const seen = { ran: [] as string[], spawned: [] as { argv: string; at: number }[], killed: 0 }
  let clockNow = () => 0
  on('command.register', () => ({ value: { command: 'lode-pane' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('classic.CwdChanged', () => ({}))
  on('session.end', () => ({ sessionId: 's' }))
  on('ui.open', () => ({ value: { isPlaced: true } }))
  on('ui.status', () => ({ value: undefined }))
  on('process.run', (_, e) => {
    const argv = e.argv.join(' ')
    const cwd = e.init?.cwd ?? ''
    seen.ran.push(argv)
    if (argv.startsWith('git config')) return answer(0, `${STAMPS[cwd]}\n`)
    if (argv === 'lode status --json') return answer(0, JSON.stringify(STATUS))
    if (argv === 'lode doc progress WL-SPEC-90 --json') return answer(0, JSON.stringify(SPEC))
    if (argv === 'lode event tail --limit 1 --json') return answer(0, JSON.stringify({ events: [{ id: 70 }], next_after: 70 }))

    return answer(1)
  })
  on('process.spawn', async function* (_, e, next) {
    const child = children(seen.spawned.length)
    seen.spawned.push({ argv: e.argv.join(' '), at: clockNow() })
    try {
      for (const f of child.frames) yield { stream: 'stdout' as const, text: `${JSON.stringify(f)}\n` }
      if (child.exit !== undefined) {
        if (child.exit) yield { stream: 'stderr' as const, text: child.exit }
        return { value: { code: 1, signal: null } }
      }
      await new Promise(resolve => next.signal.addEventListener('abort', () => resolve(undefined)))
    } finally {
      if (child.exit === undefined) seen.killed++
    }

    return { value: { code: null, signal: 'SIGTERM' } }
  })

  return { seen, setClock: (now: () => number) => (clockNow = now) }
}

const start = async ($: Engine, on: On, children: (n: number) => Child, store: Record<string, unknown>) => {
  const { seen, setClock } = host(on, children)
  mock.store(on, { pins: { worklode: ['WL-SPEC-90'] }, ...store })
  const clock = mock.clock(on)
  setClock(clock.now)
  await $.session.start({ cwd: STAMPED, surface: 'terminal', isInteractive: true })
  await clock.settle()

  return { seen, clock }
}

const reads = (ran: string[]) => ran.filter(a => a === 'lode doc progress WL-SPEC-90 --json').length

test('a burst of three events within a second causes one read', async ($, on) => {
  const frames = [at('doc', '90'), at('rule', 'WL-REQ-5'), at('task', 'WL-2')].map((f, i) => ({ ...f, id: 100 + i }))
  const { seen, clock } = await start($, on, n => (n === 0 ? { frames } : { frames: [] }), { lastEvent: { worklode: 99 } })
  const before = reads(seen.ran)

  await clock.advance(999)
  expect(reads(seen.ran)).toBe(before)
  await clock.advance(1)
  expect(reads(seen.ran)).toBe(before + 1)
  await clock.advance(5000)
  expect(reads(seen.ran)).toBe(before + 1)
  expect(seen.spawned[0]?.argv).toBe('lode event tail --follow --project worklode --json --after 99')
})

test('a child exit restarts with the stored id after 1 s, then 2 s', async ($, on) => {
  const { seen, clock } = await start($, on, n => (n < 2 ? { frames: [{ id: 41 + n }], exit: '' } : { frames: [] }), {
    lastEvent: { worklode: 40 },
  })
  expect(seen.spawned).toEqual([{ argv: 'lode event tail --follow --project worklode --json --after 40', at: 0 }])

  await clock.advance(999)
  expect(seen.spawned.length).toBe(1)
  await clock.advance(1)
  expect(seen.spawned[1]).toEqual({ argv: 'lode event tail --follow --project worklode --json --after 41', at: 1000 })
  await clock.advance(1999)
  expect(seen.spawned.length).toBe(2)
  await clock.advance(1)
  expect(seen.spawned[2]).toEqual({ argv: 'lode event tail --follow --project worklode --json --after 42', at: 3000 })
})

test('a closed bus resumes from the id its exit names', async ($, on) => {
  const { seen, clock } = await start($, on, n => (n === 0 ? { frames: [], exit: 'event bus closed; last event id 57, resume with --after 57\n' } : { frames: [] }), {
    lastEvent: { worklode: 50 },
  })
  await clock.advance(1000)
  expect(seen.spawned[1]?.argv).toBe('lode event tail --follow --project worklode --json --after 57')
})

test('with no stored id the follow starts after the head', async ($, on) => {
  const { seen } = await start($, on, () => ({ frames: [] }), {})
  expect(seen.spawned[0]?.argv).toBe('lode event tail --follow --project worklode --json --after 70')
  expect(seen.ran.filter(a => a.startsWith('lode event tail'))).toEqual(['lode event tail --limit 1 --json'])
})

test('a task change stops the child', async ($, on) => {
  const { seen, clock } = await start($, on, () => ({ frames: [] }), { lastEvent: { worklode: 40 } })
  expect(seen.spawned.length).toBe(1)

  await $.classic.CwdChanged({ old_cwd: STAMPED, new_cwd: OTHER })
  await clock.settle()

  expect(seen.killed).toBe(1)
  expect(seen.spawned.length).toBe(2)
})

test('the session end stops the child', async ($, on) => {
  const { seen, clock } = await start($, on, () => ({ frames: [] }), { lastEvent: { worklode: 40 } })

  await $.session.end({ reason: 'other', sessionId: 's', resume: { id: 's' } })
  await clock.settle()

  expect(seen.killed).toBe(1)
})
