// Pure view model for the task pane (WL-RULE-1932). No I/O: every function
// takes what the lode commands printed and returns what the pane draws.

import type { Brief, GovernedRule, ProgressSpec } from '../types'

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

/** The task reasons in WL-REQ-1935's order of urgency. */
export const URGENCY = ['your_turn', 'failing', 'idle', 'machine', 'working', 'blocked']

// The status line entry of WL-REQ-1940: the first focus spec's most urgent
// task reason with a count, in WL-REQ-1935's order. A spec with no task
// reason, or whose open tasks are all working or machine, shows its next act.
// No spec clears the entry. The task id stays with lode-statusline.
export const statusText = (progress: ProgressSpec[]): string | undefined => {
  const s = progress[0]
  if (!s) return undefined
  const counts = (s.counts ?? []).filter(c => URGENCY.includes(c.state) && c.count > 0)
  const busy = counts.every(c => c.state === 'working' || c.state === 'machine')
  const c = busy ? undefined : counts.sort((a, b) => URGENCY.indexOf(a.state) - URGENCY.indexOf(b.state))[0]
  const what = c ? `${c.count} ${c.state.replace(/_/g, ' ')}` : s.next?.text
  const ref = s.ref.replace(/^[A-Z][A-Z0-9]*-/, '')

  return what ? `${ref} · ${what}` : ref
}

/** Shown label for a rule's source: invariants read `inv`. */
export const sourceLabel = (r: GovernedRule): string => (r.source === 'invariant' ? 'inv' : r.source)

// A rule change row's version (WL-REQ-1936): both versions when the rule
// is newer, else `inv` for an invariant, else the governed version.
export const versionLabel = (r: GovernedRule): string => {
  if (r.current > r.rule_version) return `v${r.rule_version} → v${r.current}`

  return r.source === 'invariant' ? 'inv' : `v${r.rule_version}`
}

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
