---
description: Start a coding subagent that claims tasks via Worklode and executes them, in a loop
model: sonnet
argument-hint: "[task-id | spec-ref | milestone-ref | bugs | unblock] [--project P] [--kind K] [--strict-focus] [--max N]"
allowed-tools: Bash(lode *) Bash(git *)
disable-model-invocation: true
---

Invocation arguments: $ARGUMENTS

Start a @lode-worker agent with the instructions below. If no agent of that
type is available, follow them yourself.

## Resolve the focus

Read $ARGUMENTS once and resolve it to exactly one **selection rule** — the
command that picks the next task on every pass of the loop. Scope flags
(`--project <key>`, `--repo <owner/name>`) apply to every rule: pass them
through verbatim. `--max <n>` stops the loop after n tasks; the default is
unbounded.

| $ARGUMENTS | Focus | Selection rule |
|---|---|---|
| nothing | any ready task | `lode work next --json` |
| `--kind <k>`, `--strict-focus` | narrowed ready set | the same, with those flags |
| bugs, bugfixes, chores, "clean up" | maintenance | `lode work next --kind bug --json`, then `--kind chore` once it returns nothing |
| a spec (`032`, `WL-SPEC-32`), a plan ref (`WL-PLAN-7`), or "finish <feature>" | one spec through to done | see **Spec focus** |
| a milestone (`WL-MILE-2`) | one milestone's tasks | the **scoped frontier** with `--milestone <ref>` |
| unblock, unblocking, "get things moving" | clear blockers | see **Unblock focus** |
| a bare task id (`WL-429`) | that task, then stop | `lode work next WL-429 --json` |

Anything else in $ARGUMENTS is context for the work, not command input: never
pass it to `lode`. Carry it to each task's subagent as standing guidance, and
say that you did.

**Scoped frontier.** `lode task frontier --json` is the ready set (WL-REQ-98)
in pickup order. It leaves out a task with an open `dependsOn` prerequisite, a
task its plan's ordering holds, and human-only, leased and container tasks.
`lode task list --status ready` filters on state alone and returns all of
those, so never pick from it. To keep the pick inside one plan or milestone,
take the first frontier task whose id `lode task list <scope> --status ready
--json` also returns, where `<scope>` is `--plan <ref>` or `--milestone <ref>`.
The frontier has no scope flag of its own, so this intersection is the loop's
job.

**Spec focus.** `lode doc todo <ref> --json` is the spec's execution queue,
already in dependency order. Walk it each pass:

- `unexecuted` — the scoped frontier with `--plan <that item's plan ref>`.
  An empty result means every open task of that plan waits on a prerequisite
  or is already taken: move to the next item. `doc todo` types an item
  `blocked` only for a plan `requires` edge (WL-REQ-191), so a plan held by a
  plan-level `blockedBy` edge still reads `unexecuted` here.
- `unplanned`, `plan-draft`, `blocked` — not loop work. Each needs a
  plan written or a human to accept one. Note it and move to the next item.

When no item yields a pick, the loop has taken the spec as far as it can for
now: report what is left, by type, name the plans whose open tasks all wait,
and stop.

**Unblock focus.** `lode task blockers --json` returns `trees`, one per blocked
or merge-held task. Count how often each id appears across every `blockers` array, and pick
the `"state": "ready"` blocker with the highest count — ties break on lower
`depth`, then on list order. Recount on every pass: landing one blocker
reshapes the rest.

## The loop

1. Run the selection rule. Nothing selected, or `--max` reached: report why and
   stop.
2. Claim: `lode work next <id> --json` when the rule picked an id (a
   `lode work next` rule claims on its own). `"claimed": false` means another worker
   took it — reselect.
3. `cd` into the JSON's `worktree`. The `brief` is the context contract; do not
   spelunk the repo to reconstruct it. A brief too thin to work from is a
   decomposition signal, not a research prompt: `lode task edit <id>
   --needs-decomposition=true`, `lode work block`, back to 1.
4. Dispatch **one subagent per task** to do the work in that worktree, handing
   it the worktree path, the brief verbatim, and any standing guidance from
   $ARGUMENTS. Tier it per the delegation table in the working-under-worklode
   skill. It commits, pushes the branch, and opens the PR; it arms auto-merge
   only when you tell it no review is needed (step 5), and it does not call
   `submit`. One task per subagent is what keeps this loop's own context from
   filling up over a long run.
5. Judge its report yourself — that judgment is the whole reason this loop is
   an agent and not a shell script. Confirm the commits actually landed on that
   worktree's branch (`git -C <worktree> log --oneline origin/main..HEAD`)
   before believing a DONE. Then decide whether the change needs a human
   reviewer, against WL-REQ-1325's list in /lode:done. You hold the lease, so
   you open it: `lode review add <id> --reason "<why>"`, and the PR is not
   armed for auto-merge (WL-REQ-1779). Otherwise arm it (`gh pr merge --auto
   --squash`). Then `lode work submit --json`, or `lode work
   block --on <id> --json` when the report names a real blocker. Neither
   command removes the worktree itself (`lode work` only ever creates
   one) — from the main repo, run `git worktree remove <worktree>` (add
   `--force` only if it refuses over untracked build artifacts, never over
   uncommitted edits) so an unattended run doesn't leave one behind per task.
   If you abandon the claim instead, run `lode task release <id>` before
   removing the worktree: removal alone leaves the lease held. Back to 1.

Load the working-under-worklode skill before the first task.
