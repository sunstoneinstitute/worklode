// What the reply links read (WL-REQ-1943): project keys and the server URL,
// read once per session.
export type Links = { keys: string[]; serverURL: string }

/** The fields of `lode task brief --json` the pane reads. */
export type Brief = {
  // plan_doc is the numeric id of the task's plan, absent without one.
  task: { id: string; state: string; title: string; assignee?: string; plan_doc?: number }
  branch: string
  open_blockers: { id: string; title?: string }[]
  blocking_plans: { ref: string; title: string }[]
  lease: Lease | null
  governed_by: GovernedRule[]
}

export type Lease = { expires_at: string; actor_id?: string }

export type GovernedRule = {
  rule: string
  rule_version: number
  current: number
  heading: string
  status: string
  source: string
  // A withdrawn rule's replacements.
  resolves_to?: string[]
}

/** The fields of `lode doc show <plan> --json` the pane reads: its edges. */
export type PlanDoc = {
  ref: string
  edges: { type: string; to_kind: string; to_key: string; to_number: number }[] | null
}

/** The fields of `lode show <rule> --json` the pane reads: where it is arranged. */
export type RuleShow = { ref: string; arranged_in: { doc_ref: string }[] | null }

/** The fields of `lode doc progress --json` (the project read) the pane reads. */
export type ProjectProgress = {
  project: string
  groups: { key: string; specs: ProgressSpec[] | null }[]
}

export type ProgressSpec = {
  ref: string
  title: string
  plans: ProgressPlan[] | null
  // Open tasks per stall reason, in WL-REQ-1962's order.
  counts: { state: string; count: number }[] | null
}

export type ProgressPlan = {
  ref: string
  title: string
  status: string
  owner?: string
  tasks: ProgressTask[] | null
}

// stall is the reason for the reading actor (WL-REQ-1962), absent when landed.
export type ProgressTask = { id: string; title: string; state: string; stall?: string }

/** The fields of `lode status --json` the pane reads. */
export type Status = {
  worktree: string
  task?: { id: string; state: string }
  project: string
  server_url?: string
  actor?: string
}

// The session's task and what the pane read about it (WL-REQ-1934), read at
// session start and on each change of the session's directory.
export type Session = {
  cwd: string
  taskId: string
  status: Status | null
  brief: Brief | null
  branchExists: boolean
}

// The pane's focus (WL-REQ-1934): spec refs in order, then the other
// stalled specs, read with the session.
export type Focus = { specs: string[]; others: ProgressSpec[] }

declare module 'claude-code' {
  interface PluginState {
    // shown: each opened rule row's `lode show --inline` text, by rule ref.
    // change: the opened rule change and its diff; an empty rule is none.
    // pins are not here: they live in the mod's store, `pins[<project>]`.
    'lode-pane': {
      links: Links
      session: Session
      shown: Record<string, string>
      change: { rule: string; diff: string }
      focus: Focus
    }
  }
}
