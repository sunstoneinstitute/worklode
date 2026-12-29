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
// reason with a count. A draft plan the subject owns (`accept`) counts as
// your_turn; working and machine need nobody and are skipped. A spec with
// none of RANKED shows its next act. No spec clears the entry. The task id
// stays with lode-statusline.
const RANKED = ['your_turn', 'accept', 'failing', 'idle', 'blocked']

const reasonLabel = (state: string): string => (state === 'accept' ? 'to accept' : state.replace(/_/g, ' '))

export const statusText = (progress: ProgressSpec[]): string | undefined => {
  const s = progress[0]
  if (!s) return undefined
  const c = (s.counts ?? [])
    .filter(c => RANKED.includes(c.state) && c.count > 0)
    .sort((a, b) => RANKED.indexOf(a.state) - RANKED.indexOf(b.state))[0]
  const what = c ? `${c.count} ${reasonLabel(c.state)}` : s.next?.text
  const ref = s.ref.replace(/^[A-Z][A-Z0-9]*-/, '')

  return what ? `${ref} · ${what}` : ref
}

// The pane lines of WL-REQ-1942, from a failed lode read, by lode's exit
// code (WL-REQ-1965): 3 unauthenticated, 5 not found, 7 unreachable. Exit -1
// is a run that could not start or timed out (session.ts), its reason in
// stderr. Any other failure, such as `lode status` in a directory bound to no
// task, has no line.
export const failureLine = (ran: { exitCode: number; stderr?: string } | undefined, taskId: string): string | undefined => {
  if (!ran || ran.exitCode === 0) return undefined
  const err = ran.stderr ?? ''
  if (ran.exitCode === -1 && /ENOENT|not found/i.test(err)) return 'lode not found'
  if (ran.exitCode === -1 && /timeout|timed out/i.test(err)) return 'server unreachable, retrying'
  if (ran.exitCode === 3) return 'not signed in: run lode login'
  if (ran.exitCode === 7) return 'server unreachable, retrying'
  if (taskId && ran.exitCode === 5) return `task ${taskId} not found`

  return undefined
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
