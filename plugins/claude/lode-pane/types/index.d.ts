// What the reply links read (WL-REQ-1943): project keys and the server URL,
// read once per session.
export type Links = { keys: string[]; serverURL: string }

/** The fields of `lode task brief --json` the pane reads. */
export type Brief = {
  task: { id: string; state: string; title: string; assignee?: string }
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

declare module 'claude-code' {
  interface PluginState {
    // shown: each opened rule row's `lode show --inline` text, by rule ref.
    // change: the opened rule change and its diff; an empty rule is none.
    'lode-pane': { links: Links; session: Session; shown: Record<string, string>; change: { rule: string; diff: string } }
  }
}
