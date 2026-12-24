import { expect, test } from 'claude-code/testing'

import type { ProgressSpec } from '../types'
import {
  type Brief,
  type GovernedRule,
  chooseView,
  refURL,
  ruleChanges,
  sourceLabel,
  statusText,
  taskIdFromDir,
  versionLabel,
} from './model'

const rule = (over: Partial<GovernedRule> = {}): GovernedRule => ({
  rule: 'WL-REQ-1',
  rule_version: 1,
  current: 1,
  heading: 'h',
  status: 'accepted',
  source: 'plan',
  ...over,
})

const brief = (over: Partial<Brief['task']> = {}, rest: Partial<Brief> = {}): Brief => ({
  task: { id: 'WL-1', state: 'in_progress', title: 't', ...over },
  branch: 'WL-1-t',
  open_blockers: [],
  blocking_plans: [],
  lease: { expires_at: '2026-12-22T08:42:30Z' },
  governed_by: [],
  ...rest,
})

test('chooseView follows the rows of WL-REQ-1934', () => {
  const cases: [string, string, Brief | null, boolean, string][] = [
    ['no task id', '', null, false, 'picking'],
    ['no task id, branch present', '', brief(), true, 'picking'],
    ['merged', 'WL-1', brief({ state: 'merged' }), true, 'stale'],
    ['deployed_dev', 'WL-1', brief({ state: 'deployed_dev' }), true, 'stale'],
    ['deployed_prod', 'WL-1', brief({ state: 'deployed_prod' }), true, 'stale'],
    ['abandoned', 'WL-1', brief({ state: 'abandoned' }), true, 'stale'],
    ['branch missing', 'WL-1', brief(), false, 'stale'],
    ['in progress, branch exists', 'WL-1', brief(), true, 'task'],
    ['in review, branch exists', 'WL-1', brief({ state: 'in_review' }), true, 'task'],
  ]
  for (const [name, id, b, branch, want] of cases) expect(chooseView(id, b, branch), name).toBe(want)
})

test('ruleChanges lists newer and withdrawn rules', () => {
  const same = rule({ rule: 'A' })
  const newer = rule({ rule: 'B', current: 2 })
  const withdrawn = rule({ rule: 'C', status: 'withdrawn' })
  const inv = rule({ rule: 'D', source: 'invariant', current: 3, rule_version: 1 })
  const cases: [string, GovernedRule[], string[]][] = [
    ['none', [], []],
    ['unchanged', [same], []],
    ['newer', [same, newer], ['B']],
    ['withdrawn', [withdrawn], ['C']],
    ['invariant newer', [inv], ['D']],
    ['order kept', [withdrawn, same, newer], ['C', 'B']],
  ]
  for (const [name, gov, want] of cases)
    expect(ruleChanges(brief({}, { governed_by: gov })).map(r => r.rule), name).toEqual(want)
})

// Shaped like `lode doc progress <spec> --json`: counts in WL-REQ-1962's order.
const read = (counts: [string, number][] | null): ProgressSpec => ({
  ref: 'WL-SPEC-90',
  title: 'The Claude Code task pane',
  next: { kind: 'in_progress', text: '4 open task(s) in WL-PLAN-180' },
  sections: [],
  plans: [],
  counts: counts && counts.map(([state, count]) => ({ state, count })),
})

test('statusText builds the WL-REQ-1940 entry', () => {
  const cases: [string, ProgressSpec[], string | undefined][] = [
    ['your_turn before idle', [read([['your_turn', 2], ['idle', 3]])], 'SPEC-90 · 2 your turn'],
    ['first focus spec only', [read([['failing', 1]]), read([['your_turn', 5]])], 'SPEC-90 · 1 failing'],
    // The read lists WL-REQ-1962's order; the entry ranks WL-REQ-1935's.
    ['idle before blocked', [read([['blocked', 2], ['machine', 1], ['idle', 1]])], 'SPEC-90 · 1 idle'],
    // working and machine need nobody, so they never rank.
    ['blocked, not working', [read([['blocked', 1], ['working', 1]])], 'SPEC-90 · 1 blocked'],
    ['all working or machine: the next act', [read([['machine', 1], ['working', 2]])], 'SPEC-90 · 4 open task(s) in WL-PLAN-180'],
    // A draft plan the subject owns counts as your_turn (WL-REQ-1962).
    ['accept is your turn', [read([['idle', 3], ['accept', 1], ['unplanned', 2]])], 'SPEC-90 · 1 to accept'],
    ['unplanned alone: the next act', [read([['unplanned', 2]])], 'SPEC-90 · 4 open task(s) in WL-PLAN-180'],
    ['no stall: the next act', [read([])], 'SPEC-90 · 4 open task(s) in WL-PLAN-180'],
    ['null counts: the next act', [read(null)], 'SPEC-90 · 4 open task(s) in WL-PLAN-180'],
    ['empty focus clears', [], undefined],
  ]
  for (const [name, progress, want] of cases) expect(statusText(progress), name).toBe(want)
})

test('sourceLabel shows invariants as inv', () => {
  expect(sourceLabel(rule({ source: 'invariant' }))).toBe('inv')
  expect(sourceLabel(rule({ source: 'plan' }))).toBe('plan')
})

test('taskIdFromDir reads the id a worktree directory name starts with', () => {
  const cases: [string, string][] = [
    ['/repo/.worktrees/WL-1625-find-the-task', 'WL-1625'],
    ['/repo/.worktrees/DP-3', 'DP-3'],
    ['/repo/.worktrees/WL-9-x/', 'WL-9'],
    ['/repo/worklode', ''],
    ['/', ''],
  ]
  for (const [dir, want] of cases) expect(taskIdFromDir(dir)).toBe(want)
})

test('versionLabel shows the governed version, inv, or both versions', () => {
  const cases: [string, GovernedRule, string][] = [
    ['plan rule', rule({ rule_version: 2, current: 2 }), 'v2'],
    ['invariant', rule({ source: 'invariant' }), 'inv'],
    ['newer', rule({ rule_version: 1, current: 2 }), 'v1 → v2'],
    ['newer invariant', rule({ source: 'invariant', current: 3 }), 'v1 → v3'],
  ]
  for (const [name, r, want] of cases) expect(versionLabel(r), name).toBe(want)
})

test('refURL joins the server URL and the ref', () => {
  const cases: [string, string][] = [
    ['https://lode.example', 'https://lode.example/WL-1'],
    ['https://lode.example/', 'https://lode.example/WL-1'],
    ['', ''],
  ]
  for (const [base, want] of cases) expect(refURL(base, 'WL-1')).toBe(want)
})
