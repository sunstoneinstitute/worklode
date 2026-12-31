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

// One spec as the project read lists it, and as `lode doc progress <spec>
// --json` prints it alone (WL-REQ-1963): the fields both carry.
export type ProgressSpec = {
  // doc is the spec's row id, as an event's doc attribution names it.
  doc?: number
  ref: string
  title: string
  // WL-REQ-1335's next act, as the Progress page prints it. A focus stored
  // before the pane read it has none.
  next?: { kind: string; text: string }
  // The requirements of the spec, and nothing else in it. rule is its ref.
  sections: { anchor: string; state: string; rule?: string }[] | null
  plans: ProgressPlan[] | null
  // Open tasks per stall reason, in WL-REQ-1962's order.
  counts: { state: string; count: number }[] | null
}

export type ProgressPlan = {
  doc?: number
  ref: string
  title: string
  status: string
  owner?: string
  // The unfinished plans this plan is blockedBy.
  blocked_by?: string[]
  tasks: ProgressTask[] | null
}

// class is landed, active or unstarted. stall is the reason for the reading
// actor (WL-REQ-1962), absent when landed; blocked_by is set when it is
// blocked by a task, and turn (approval or decision) when it is your_turn.
// lease_holder is the actor with a live lease. pr and pr_url are the open
// pull request, and position its run-board line, such as "queued for merge".
export type ProgressTask = {
  id: string
  title: string
  state: string
  class: string
  position: string
  stall?: string
  blocked_by?: string
  turn?: string
  lease_holder?: string
  pr?: number
  pr_url?: string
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
// session start and on each change of the session's directory. failure is the
// pane line of a failed read (WL-REQ-1942), absent when no read failed for a known cause.
export type Session = {
  cwd: string
  taskId: string
  status: Status | null
  brief: Brief | null
  branchExists: boolean
  failure?: string
}

// The pane's focus (WL-REQ-1934): spec refs in order, each focus spec's own
// read in the same order, then the other stalled specs, read with the session.
export type Focus = { specs: string[]; progress: ProgressSpec[]; others: ProgressSpec[] }

// A ref the pane draws, as its actions menu reads it (WL-REQ-1964). A task
// carries its plan, PR, blocker and turn; a section line carries the rules
// of every unplanned section of its spec; a spec whether it is pinned.
export type Entity =
  | { kind: 'task'; ref: string; plan?: string; pr?: number; prURL?: string; blocker?: string; turn?: string }
  | { kind: 'plan'; ref: string }
  | { kind: 'section'; ref: string; rules: string[] }
  | { kind: 'spec'; ref: string; pinned?: boolean }
  | { kind: 'rule'; ref: string }

// The open actions menu: the entity and its stall reason; none is closed.
export type Menu = { entity: Entity | null; reason: string }

declare module 'claude-code' {
  interface PluginState {
    // change: the opened rule change and its diff; an empty rule is none.
    // pins are not here: they live in the mod's store, `pins[<project>]`.
    'lode-pane': {
      links: Links
      session: Session
      change: { rule: string; diff: string }
      focus: Focus
      menu: Menu
    }
  }
}
