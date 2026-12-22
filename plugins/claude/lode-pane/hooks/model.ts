// Pure view model for the task pane (WL-RULE-1932). No I/O: every function
// takes what the lode commands printed and returns what the pane draws.

import type { Brief, GovernedRule, Lease } from '../types'

export type { Brief, GovernedRule, Lease, Status } from '../types'

/** The fields of `lode task list --json` the pane reads. */
export type TaskList = { tasks: { id: string; title: string; state: string; branch: string }[] }

export type View = 'picking' | 'stale' | 'task'

const CLOSED = ['merged', 'deployed_dev', 'deployed_prod', 'abandoned']

// The rows of WL-REQ-1934, in order.
export const chooseView = (
  taskId: string,
  brief: Brief | null,
  branchExists: boolean,
): View => {
  if (!taskId) return 'picking'
  if (!branchExists || (brief && CLOSED.includes(brief.task.state))) return 'stale'

  return 'task'
}

// WL-REQ-1936: newer than the governed version, or withdrawn.
export const ruleChanges = (brief: Brief): GovernedRule[] =>
  brief.governed_by.filter(r => r.current > r.rule_version || r.status === 'withdrawn')

/** Whole minutes left on the lease, or "no lease". Never negative. */
export const leaseLeft = (lease: Lease | null, now: Date): number | 'no lease' => {
  if (!lease) return 'no lease'

  return Math.max(0, Math.floor((Date.parse(lease.expires_at) - now.getTime()) / 60000))
}

// The status line entry of WL-REQ-1940. The task id stays with lode-statusline.
export const statusText = (
  brief: Brief | null,
  changes: GovernedRule[],
  now: Date = new Date(),
): string => {
  if (!brief) return ''
  const left = leaseLeft(brief.lease, now)
  const parts = [brief.task.state, left === 'no lease' ? left : `lease ${left}m`]
  if (changes.length) parts.push(`${changes.length} rule change${changes.length > 1 ? 's' : ''}`)

  return parts.join(' · ')
}

/** Shown label for a rule's source: invariants read `inv`. */
export const sourceLabel = (r: GovernedRule): string => (r.source === 'invariant' ? 'inv' : r.source)

// The task view's version column (WL-REQ-1935): both versions when the rule
// is newer, else `inv` for an invariant, else the governed version.
export const versionLabel = (r: GovernedRule): string => {
  if (r.current > r.rule_version) return `v${r.rule_version} → v${r.current}`

  return r.source === 'invariant' ? 'inv' : `v${r.rule_version}`
}

/** The header's second line: state, assignee, and lease time left. */
export const headerLine = (brief: Brief, now: Date = new Date()): string => {
  const left = leaseLeft(brief.lease, now)
  const who = brief.task.assignee || brief.lease?.actor_id || ''

  return [brief.task.state, who, left === 'no lease' ? left : `lease ${left}m left`]
    .filter(Boolean)
    .join(' · ')
}

/** "Blocked by": open blockers, then unfinished plans ordered before this one. */
export const blockedBy = (brief: Brief): { ref: string; title: string }[] => [
  ...brief.open_blockers.map(b => ({ ref: b.id, title: b.title ?? '' })),
  ...(brief.blocking_plans ?? []).map(p => ({ ref: p.ref, title: p.title })),
]

/** The cockpit URL of a ref (WL-RULE-1306), or empty without a server URL. */
export const refURL = (serverURL: string, ref: string): string => {
  const base = serverURL.replace(/\/+$/, '')

  return base && `${base}/${ref}`
}

// The task id in a worktree's directory name, as the hooks read it (WL-REQ-1719).
// ponytail: matches any directory, not only those under worktree_dir; check
// the parent if a main checkout's name ever carries an id.
export const taskIdFromDir = (dir: string): string =>
  /[A-Z][A-Z0-9]*-[0-9]+/.exec(dir.split('/').filter(Boolean).pop() ?? '')?.[0] ?? ''
