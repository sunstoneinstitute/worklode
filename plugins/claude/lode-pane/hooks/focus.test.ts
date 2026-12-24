import { type Engine, expect, mock, test } from 'claude-code/testing'

import type { Brief, PlanDoc, ProgressSpec, ProgressTask, ProjectProgress, RuleShow } from '../types'
import { type FocusInput, focusSpecs, otherSpecs } from './focus'

const brief = (plan_doc?: number, governed_by: Brief['governed_by'] = []): Brief => ({
  task: { id: 'WL-1', state: 'in_progress', title: 't', plan_doc },
  branch: 'WL-1-t',
  open_blockers: [],
  blocking_plans: [],
  lease: null,
  governed_by,
})

const covers = (key: string, n: number) => ({ type: 'covers', to_kind: 'spec', to_key: key, to_number: n })

// Shaped like `lode doc show <plan> --json`: covers edges to two specs, one twice.
const PLAN: PlanDoc = {
  ref: 'WL-PLAN-9',
  edges: [
    { type: 'blockedBy', to_kind: 'plan', to_key: 'WL', to_number: 8 },
    covers('WL', 90),
    covers('WL', 82),
    covers('WL', 90),
  ],
}

const gov = (rule: string, source: string) => ({
  rule, rule_version: 1, current: 1, heading: rule, status: 'accepted', source,
})

// Shaped like `lode show <rule> --json`.
const RULES: RuleShow[] = [
  { ref: 'WL-REQ-5', arranged_in: [{ doc_ref: 'WL-SPEC-75' }] },
  { ref: 'WL-REQ-6', arranged_in: [{ doc_ref: 'WL-SPEC-77' }, { doc_ref: 'WL-SPEC-75' }] },
  { ref: 'WL-REQ-7', arranged_in: null },
]

const spec = (
  ref: string,
  counts: [string, number][] | null,
  plans: ProgressSpec['plans'] = [],
): ProgressSpec => ({
  ref,
  title: ref,
  plans,
  counts: counts && counts.map(([state, count]) => ({ state, count })),
})

const task = (id: string, stall?: string, more: Partial<ProgressTask> = {}): ProgressTask => ({
  id,
  title: id,
  state: 'ready',
  class: 'unstarted',
  position: '',
  stall,
  ...more,
})

// Shaped like `lode doc progress --json`: groups may hold null specs, plans or tasks.
const PROGRESS: ProjectProgress = {
  project: 'worklode',
  groups: [
    {
      key: 'active',
      specs: [
        spec('WL-SPEC-82', [['blocked', 2], ['idle', 1]], [
          { ref: 'WL-PLAN-1', title: '', status: 'accepted', tasks: [task('WL-10', 'blocked', { lease_holder: 'stig' }), task('WL-11', 'idle')] },
        ]),
        spec('WL-SPEC-90', [['your_turn', 1], ['working', 1]], [
          { ref: 'WL-PLAN-2', title: '', status: 'accepted', tasks: [task('WL-12', 'your_turn', { turn: 'approval' })] },
          { ref: 'WL-PLAN-3', title: '', status: 'accepted', tasks: null },
        ]),
        spec('WL-SPEC-75', [['failing', 1], ['idle', 3]], [
          { ref: 'WL-PLAN-4', title: '', status: 'accepted', tasks: [task('WL-13', 'working', { lease_holder: 'ola' }), task('WL-14', 'failing')] },
        ]),
        spec('WL-SPEC-77', [['your_turn', 1]], [
          { ref: 'WL-PLAN-7', title: '', status: 'accepted', tasks: [task('WL-16', 'your_turn', { turn: 'decision' })] },
        ]),
      ],
    },
    { key: 'built', specs: null },
    {
      key: 'planning',
      specs: [
        spec('WL-SPEC-73', null, [
          { ref: 'WL-PLAN-5', title: '', status: 'draft', owner: 'ann', tasks: null },
        ]),
        spec('WL-SPEC-74', [['your_turn', 2], ['idle', 1]], [
          { ref: 'WL-PLAN-6', title: '', status: 'draft', owner: 'stig', tasks: null },
        ]),
        spec('WL-SPEC-76', [['idle', 4], ['failing', 2]], null),
      ],
    },
  ],
}

const input = (over: Partial<FocusInput> = {}): FocusInput => ({
  brief: null,
  plan: null,
  rules: [],
  pins: [],
  progress: PROGRESS,
  actor: 'stig',
  ...over,
})

test('focusSpecs follows the order of WL-REQ-1934', () => {
  const cases: [string, FocusInput, string[]][] = [
    ['a task with a plan', input({ brief: brief(9), plan: PLAN, pins: ['WL-SPEC-1'] }), ['WL-SPEC-90', 'WL-SPEC-82']],
    [
      'a task without a plan',
      input({ brief: brief(undefined, [gov('WL-RULE-1', 'invariant'), gov('WL-REQ-5', 'plan'), gov('WL-REQ-6', 'manual')]), rules: RULES }),
      ['WL-SPEC-75', 'WL-SPEC-77'],
    ],
    ['a task whose plan covers no spec falls to pins', input({ brief: brief(9), plan: { ref: 'WL-PLAN-9', edges: null }, pins: ['WL-SPEC-1'] }), ['WL-SPEC-1']],
    ['pins', input({ pins: ['WL-SPEC-86', 'WL-SPEC-72'] }), ['WL-SPEC-86', 'WL-SPEC-72']],
    // stig's lease (82), an approval (90), a decision (77) and stig's draft
    // plan (74). Ola's lease (75) and ann's draft (73) are not stig's work in
    // flight. The read computes turn for its reader, so 90 and 77 hold for anyone.
    ['in flight', input(), ['WL-SPEC-82', 'WL-SPEC-90', 'WL-SPEC-77', 'WL-SPEC-74']],
    ['in flight for another actor', input({ actor: 'ann' }), ['WL-SPEC-90', 'WL-SPEC-77', 'WL-SPEC-73']],
    ['in flight for the lease holder', input({ actor: 'ola' }), ['WL-SPEC-90', 'WL-SPEC-75', 'WL-SPEC-77']],
    [
      'a decision alone is in flight',
      input({
        progress: {
          project: 'worklode',
          groups: [{ key: 'active', specs: [spec('WL-SPEC-77', [['your_turn', 1]], [{ ref: 'WL-PLAN-7', title: '', status: 'accepted', tasks: [task('WL-16', 'your_turn', { turn: 'decision' })] }])] }],
        },
      }),
      ['WL-SPEC-77'],
    ],
    ['nothing read', input({ progress: null }), []],
  ]
  for (const [name, i, want] of cases) expect(focusSpecs(i), name).toEqual(want)
})

test('otherSpecs orders the rest your_turn, then failing, then idle', () => {
  const refs = (focus: string[]) => otherSpecs(PROGRESS, focus).map(s => s.ref)
  // 73 has no counts, so it is not shown.
  expect(refs([])).toEqual(['WL-SPEC-90', 'WL-SPEC-77', 'WL-SPEC-74', 'WL-SPEC-75', 'WL-SPEC-76', 'WL-SPEC-82'])
  expect(refs(['WL-SPEC-90', 'WL-SPEC-75'])).toEqual(['WL-SPEC-77', 'WL-SPEC-74', 'WL-SPEC-76', 'WL-SPEC-82'])
  expect(otherSpecs(null, [])).toEqual([])
})

const answer = (exitCode: number, stdout = '') => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

type On = Parameters<Extract<Parameters<typeof test>[1], (...a: never[]) => unknown>>[1]

const STAMPED = '/repo/.worktrees/stamped'

// Shaped like `lode doc progress WL-SPEC-90 --json`.
const SPEC_90 = {
  ...spec('WL-SPEC-90', [['your_turn', 2], ['idle', 1]]),
  next: { kind: 'in_progress', text: '3 open task(s) in WL-PLAN-180' },
}

// Stands for the engine at session start: the worktree's task, the reads the
// focus makes, and what the pane stores.
function host(on: On, b: Brief | null, progress: ProjectProgress | null = PROGRESS) {
  const seen = { ran: [] as string[], focus: undefined as unknown, status: [] as (string | undefined)[] }
  on('state.set', (_, e, next) => {
    if (e.key === 'focus') seen.focus = e.value

    return next(e)
  })
  on('ui.status', (_, e, next) => {
    seen.status.push(e.text)

    return next(e)
  })
  on('command.register', () => ({ value: { command: 'lode-pane' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('process.run', (_, e) => {
    const argv = e.argv.join(' ')
    seen.ran.push(argv)
    if (argv.startsWith('git config')) return b ? answer(0, 'WL-1\n') : answer(1)
    if (argv === 'lode status --json') return answer(0, JSON.stringify({ worktree: '', project: 'worklode', actor: 'stig' }))
    if (argv.startsWith('lode task brief')) return b ? answer(0, JSON.stringify(b)) : answer(1)
    if (argv === 'lode doc show 9 --json') return answer(0, JSON.stringify(PLAN))
    if (argv === 'lode show WL-REQ-6 --json') return answer(0, JSON.stringify(RULES[1]))
    if (argv === 'lode doc progress --json') return progress ? answer(0, JSON.stringify(progress)) : answer(1)
    if (argv === 'lode doc progress WL-SPEC-90 --json') return answer(0, JSON.stringify(SPEC_90))

    return answer(1)
  })

  return seen
}

const OTHERS = ['WL-SPEC-90', 'WL-SPEC-77', 'WL-SPEC-74', 'WL-SPEC-75', 'WL-SPEC-76', 'WL-SPEC-82']

const reads: [string, Brief | null, Record<string, unknown>, string[]][] = [
  ['a task with a plan', brief(9), {}, ['WL-SPEC-90', 'WL-SPEC-82']],
  ['a task without one', brief(undefined, [gov('WL-RULE-1', 'invariant'), gov('WL-REQ-6', 'plan')]), {}, ['WL-SPEC-77', 'WL-SPEC-75']],
  ['pins from the mod store', null, { pins: { worklode: ['WL-SPEC-86'], other: ['X-SPEC-1'] } }, ['WL-SPEC-86']],
  ['the in-flight fallback', null, {}, ['WL-SPEC-82', 'WL-SPEC-90', 'WL-SPEC-77', 'WL-SPEC-74']],
]

for (const [name, b, store, specs] of reads) {
  test(`session start reads the focus of ${name}`, async ($, on) => {
    const seen = host(on, b)
    mock.store(on, store)
    const clock = mock.clock(on)

    await $.session.start({ cwd: STAMPED, surface: 'terminal', isInteractive: true })
    await clock.settle()

    const got = seen.focus as { specs: string[]; others: { ref: string }[] }
    expect(got.specs).toEqual(specs)
    expect(got.others.map(o => o.ref)).toEqual(OTHERS.filter(r => !specs.includes(r)))
    // Invariants are never read, and every lode run is a read (WL-RULE-1941).
    expect(seen.ran.some(a => a.includes('WL-RULE-1'))).toBe(false)
    const lode = seen.ran.filter(a => a.startsWith('lode '))
    expect(lode.every(a => /^lode (status|project list|task brief|doc show|show|doc progress|event tail) /.test(a))).toBe(true)
  })
}

// The status line entry of WL-REQ-1940 follows the stored focus.
const statuses: [string, Brief | null, ProjectProgress | null, string | undefined][] = [
  ['the first focus spec', brief(9), PROGRESS, 'SPEC-90 · 2 your turn'],
  ['an empty focus', null, null, undefined],
]

for (const [name, b, progress, want] of statuses) {
  test(`session start sets the status line from ${name}`, async ($, on) => {
    const seen = host(on, b, progress)
    mock.store(on, {})
    const clock = mock.clock(on)

    await $.session.start({ cwd: STAMPED, surface: 'terminal', isInteractive: true })
    await clock.settle()

    expect(seen.status).toEqual([want])
  })
}
