// Pure view model for the task pane (WL-RULE-1932). No I/O: every function
// takes what the lode commands printed and returns what the pane draws.

/** The fields of `lode task brief --json` the pane reads. */
export type Brief = {
  task: { id: string; state: string; title: string }
  branch: string
  open_blockers: { id: string; title?: string }[]
  lease: Lease | null
  governed_by: GovernedRule[]
}

export type Lease = { expires_at: string }

export type GovernedRule = {
  rule: string
  rule_version: number
  current: number
  heading: string
  status: string
  source: string
}

/** The fields of `lode status --json` the pane reads. */
export type Status = {
  worktree: string
  task?: { id: string; state: string }
  project: string
  server_url?: string
  actor?: string
}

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
