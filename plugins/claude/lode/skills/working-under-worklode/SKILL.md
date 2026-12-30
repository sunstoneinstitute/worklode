---
name: working-under-worklode
description: Use when working inside a Worklode worktree (under .worktrees/) — the done/block/release judgment loop for leased tasks
---

# Working under Worklode

You are in a worktree bound to a leased task. Machinery (hooks) already
handles lease renewal, resume, and release — NEVER think about heartbeats,
renewal, or lease TTLs; committing at a normal cadence is the heartbeat.

## Without the `lode` binary

When `command -v lode` fails and the Worklode MCP server is connected, pass the
same arguments to its `lode` tool and use the GitHub MCP tools in place of `gh`.
Replace the `work` commands with the session-key lease (WL-REQ-265): `task claim
<id> --worktree mcp:<session id>`, `task renew <id>`, `task submit <id>` or `task
block <id> --by <id>`, then `task release <id>`. `task start` takes no lease.

## The three judgments that are yours

**Done** — a task is done when its definition-of-done / Deliverable holds,
not when code is written. The task body is the contract. Tests pass, the deliverable exists where it
should. Then push the branch and open its PR. Check the change against
WL-REQ-1325's list (migrations and stored data, auth and secrets, deploy and
CI, removed CLI verbs, routes or wire fields, a departure from a governing
rule or an open plan question, an unresolved doubt; /lode:done spells it
out). If any applies, run `lode review add <task> --reason "<why>"` and do
not arm auto-merge: the review holds the merge until an `approved` verdict
(WL-REQ-1779). Otherwise arm auto-merge (`gh pr merge --auto --squash`).
Then run /lode:done, which submits the task for review and releases the
lease. It does not mark the task `merged`; that
lands when the merge queue lands the PR.

**Block** — block (don't push through) when progress requires a decision or
artifact outside this task's scope: a missing dependency, a design decision
someone must make, an unmet precondition. Record it honestly with
/lode:block so the frontier reflects reality. Push through minor obstacles
that are within scope.

**Release without done/block** — if you must abandon the worktree with the
task genuinely still workable (wrong fit, user redirected you), run
`lode task release <id>` before `git worktree remove`. Removing the worktree
does not release the lease: it holds until the sweeper expires it, up to two
hours after the last commit. Don't mark done what isn't.

## When the plan or spec does not cover the case

Do not improvise the design, and do not stop for a human. Run the ladder:

1. **Record it.** `lode task gap <docref> --reason "<what it does not cover>"`.
   That is all it takes if you can proceed anyway.
2. **Spawn a fixer subagent** at the tier the fix requires: a plan defect goes
   to the planning tier, a spec defect above it. Bracket it with
   `lode task fix --phase started --doc <docref> --tier plan|spec` before and
   `lode task fix --phase finished --outcome <outcome>` after.
3. **Act on the outcome:**

| Outcome | What it means | You |
|---|---|---|
| `resolved` | fixed in place, nothing else pinned that text | continue the task |
| `substantive` | the fix changed what the document asserts | stop; the amendment needs review |
| `escalated` | not fixed, or it needs human judgment | run `lode task escalate --to plan\|spec --reason "..."` and stop |

**Uncertain counts as substantive.** Under pressure to keep going you will be
tempted to call your own fix cosmetic. If you are not sure, it is substantive.

A change is substantive when it removes, reverses or narrows a normative
statement, moves a default or a threshold, adds work the plan does not
contain, or contradicts another section. Non-substantive is only this:
wording that changes no assertion, an added example, a repaired reference,
or filling a gap the document was silent on.

A spec defect is a rule change: the fixer edits the rule with `lode rule
edit`, and the rule's owner lands it with `lode rule accept` (`--substantive`
when it is). `lode rule referrers <ref>` shows what the edit reaches and marks
what makes it substantive. The fixer can also amend an accepted document in place with
`lode doc edit --substantive`, or `lode doc edit --note "<what changed and
why>"` when it is not. Some edits are refused whichever flag you pass: a section open work
already points at, a schema, migration, API surface, CLI flag, event name,
enum, ontology term or definition of done. The server names the rule that
fired, and that edit needs a full revision (`lode doc revise`), which is
human work — escalate instead.
`lode doc note <ref>#sec-N --body "..."` records a defect nobody is fixing.

## Before you call it done

Two ways a check lies, both seen in one day (WL-357, WL-358, WL-371, WL-378):

**The deployed fix may not be the code you ran.** `lode` ships as client and
server. A change under `internal/cmd/`, `internal/designdoc/` or
`internal/hookrun/` lands in the *binary*; a task reaching `deployed_dev` says
nothing about it. Rerunning a reproduction against a stale local `lode`
reproduces the old behaviour whatever shipped — that mistake reported a correct
fix as broken, reopened the task, and cost a redundant PR. Read the diff: if it
touches the client, rebuild before you retest.

**Capability is not occurrence.** Code that *permits* a transition is not
evidence it happened that way. Reading the source for the endpoint that could
have caused a state change yields a confident wrong story just as readily as a
right one. Worklode keeps the actual record — `lode task timeline <id>`, plus `git
reflog` for anything a hook did — so ask what happened rather than what was
possible.

Both reduce to one habit: name the evidence for the claim you are about to
make. "The reproduction passes" is a claim about a binary; "a worker ran X" is
a claim about an event log. Neither is established by reading code.

## Context discipline

The brief is the context contract. If it is not enough to do the work, that
is a signal the task needs decomposition — set it with
`lode task edit <id> --needs-decomposition=true` and /lode:block or report,
rather than spelunking the repo to reverse-engineer intent.

## When you delegate

You do the leased task's work yourself — no dispatch needed. This section
applies only when the task is big enough that you fan out subagents
(decomposition, subagent-driven implementation, review): then you're a
coordinator and pick each subagent's tier.

**The brief comes first.** `lode task brief <id>` names the setup (agent, model
and effort) to run a task of that kind on. When you hand a whole task to a
worker, start it on that setup. To use another one on purpose, claim with
`--setup agent/model/effort`, so the lease records the choice. The table is the
fallback, for a brief with no recommendation and for part of a task. Use your
harness's column.

| What you're dispatching | Claude Code | Codex |
|---|---|---|
| Fully-specified implementation (exact files/code/tests, no open design) | `model: "sonnet"` | `gpt-5.6-terra`, `medium` |
| Review, or any task with unknowns (debugging, design gaps, plan-vs-reality) | `model: "opus"` | `gpt-5.6-sol`, `high` |
| Planning: writing or revising a plan or rules, a `design` task | `model: "fable"` | `gpt-5.6-sol`, `ultra` |
| Read-only lookup with no judgment (fact-finding, listing, summarizing search results) | `model: "haiku"` | `gpt-5.6-terra`, `low` |

- **Claude Code:** always set `model` explicitly — omitting it falls back to
  the top-level session model, silently running mechanical work on the most
  expensive tier.
- **Codex:** set both `model` and `reasoning_effort`.
- If an implementer hits ambiguity, escalate that task to the higher tier
  rather than letting it improvise.
