import { expect, test } from 'claude-code/testing'

import {
  type Brief,
  type GovernedRule,
  blockedBy,
  chooseView,
  headerLine,
  leaseLeft,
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

const now = new Date('2026-12-22T08:00:00Z')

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

test('leaseLeft gives minutes or "no lease"', () => {
  const at = (expires_at: string) => ({ expires_at })
  expect(leaseLeft(at('2026-12-22T08:42:30Z'), now)).toBe(42)
  expect(leaseLeft(at('2026-12-22T08:00:59Z'), now)).toBe(0)
  expect(leaseLeft(at('2026-12-22T07:00:00Z'), now)).toBe(0)
  expect(leaseLeft(null, now)).toBe('no lease')
})

test('statusText builds the WL-REQ-1940 entry', () => {
  const one = [rule({ current: 2 })]
  const two = [rule({ current: 2 }), rule({ status: 'withdrawn' })]
  expect(statusText(brief(), one, now)).toBe('in_progress · lease 42m · 1 rule change')
  expect(statusText(brief(), two, now)).toBe('in_progress · lease 42m · 2 rule changes')
  expect(statusText(brief(), [], now)).toBe('in_progress · lease 42m')
  expect(statusText(brief({}, { lease: null }), [], now)).toBe('in_progress · no lease')
  expect(statusText(brief({}, { lease: null }), one, now)).toBe('in_progress · no lease · 1 rule change')
  expect(statusText(null, [], now)).toBe('')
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

test('headerLine gives state, assignee and lease', () => {
  const cases: [string, Brief, string][] = [
    ['assignee', brief({ assignee: 'stig' }), 'in_progress · stig · lease 42m left'],
    ['lease holder', brief({}, { lease: { expires_at: '2026-12-22T08:42:30Z', actor_id: 'ann' } }), 'in_progress · ann · lease 42m left'],
    ['no lease', brief({}, { lease: null }), 'in_progress · no lease'],
  ]
  for (const [name, b, want] of cases) expect(headerLine(b, now), name).toBe(want)
})

test('blockedBy lists open blockers, then blocking plans', () => {
  const b = brief({}, {
    open_blockers: [{ id: 'WL-2', title: 'two' }, { id: 'WL-3' }],
    blocking_plans: [{ ref: 'WL-PLAN-4', title: 'four' }],
  })
  expect(blockedBy(b)).toEqual([
    { ref: 'WL-2', title: 'two' },
    { ref: 'WL-3', title: '' },
    { ref: 'WL-PLAN-4', title: 'four' },
  ])
  expect(blockedBy(brief())).toEqual([])
})

test('refURL joins the server URL and the ref', () => {
  const cases: [string, string][] = [
    ['https://lode.example', 'https://lode.example/WL-1'],
    ['https://lode.example/', 'https://lode.example/WL-1'],
    ['', ''],
  ]
  for (const [base, want] of cases) expect(refURL(base, 'WL-1')).toBe(want)
})
