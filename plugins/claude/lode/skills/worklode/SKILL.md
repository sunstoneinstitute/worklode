---
name: worklode
description: Use when asked to explain Worklode itself — what it is, what entities it tracks (task, rule, doc, project, deliverable, actor, approval), how task state changes automatically from GitHub/Flux webhooks vs. by hand, how to create or find a task or a spec/plan, what edges/relationships exist between objects, or how specs arrange rules, rules version, and tasks inherit governing rules. Also use for "what lode commands exist", "how do I file a bug/spec here", or when a project's CLAUDE.md points to this skill. Not for the in-worktree done/block/release judgment loop (working-under-worklode) or credential handling (lode-secrets).
---

# Worklode

Sunstone's org-wide work tracker: the `lode` CLI plus the operator-side
`lode-server`, `lode-watch` and `lode-migrate`, backed by Postgres with an
append-only event log. This skill is the mental model — the entity/edge
catalog, the task state machine, the document model, and every `lode`
command in outline. Deep detail lives one hop away in `references/`; load
those on demand, not up front.

## Entities

| Entity | Id | For |
|---|---|---|
| Task | `WL-217` | Claimable work |
| Rule | `WL-REQ-<n>` (requirement, catalogue), `WL-RULE-<n>` (every other kind) | A design rule with its own identity, kind, status and version history |
| Doc | `WL-SPEC-25`, `WL-PLAN-7`, or slug | A spec arranges rules for reading; a plan is governed by the rules its work undertakes |
| Project | slug | Umbrella over 1..n repos |
| Milestone | `WL-MILE-2` | An ordered container a project's tasks and deliverables hang off |
| Deliverable | `WL-DEL-3` | A shipped thing — state derived from reported facts, never a status a human sets |
| Actor | free text | Human, agent, or service account |
| Lease | numeric | One worktree's claim on one task |
| Approval | `(entity, id, revision)` | A required sign-off on a doc, task, deliverable or PR; `lode approval decide` settles one |
| PullRequest / Artifact / Deployment | `(repo,n)` / numeric | GitHub and delivery facts, correlated to tasks |
| Event | monotonic id | The append-only log everything else derives from |

Full grammar, plus soft-delete semantics: `references/entities-and-edges.md`.

## Task lifecycle

```
draft → ready → in_progress → in_review → merged → deployed_dev → deployed_prod
                    ↑              ↓                                    ↓
                    └──────────────┘                            released

ready / in_progress / in_review → completed   (non-code work)
```

Every pre-merged state can go to `abandoned`; every terminal-ish state
(`merged`, `deployed_dev`, `deployed_prod`, `released`, `completed`, `abandoned`) can be
sent back to `ready` by `reopen`, which requires a fresh claim.

A project can narrow this. Its workflow picks which of `in_review`,
`deployed_dev`, `deployed_prod` and `released` its tasks use, and which steps
lead into them. The other six states and every other step hold everywhere,
except `ready→in_review`, which only the built-in workflow has. `lode project
workflow <project>` shows what is in force; a project that chose nothing has
the whole diagram. A task that names its own workflow shows a `workflow` line in
`lode task show` and the brief. Details: `references/entities-and-edges.md`.

**You drive:** `draft→ready` (`task publish`), `ready→in_progress` (`task
claim`/`next` when the work needs a worktree; `task start` when it doesn't —
e.g. a design/review task that's just a judgment call, no code),
`in_progress→ready` (`task stop`/`release`), `in_progress→in_review` (`review
add`, which opens a change review; `task submit`/`work submit` move it
without one), `ready→in_review` (`review add --allow-ready`),
`in_review→in_progress` (`task rework`, or a review round requesting
changes), anything `→abandoned` (`task abandon`), non-code work `→completed` (`task complete`; refused when the task has a pull request), anything terminal-ish
`→ready` (`task reopen`).

**Webhooks drive:** `in_progress→in_review` (a GitHub PR opens against the
task), `→merged` (the merge SHA lands on the default branch via a `push`
event — not the merge itself), `merged→deployed_dev/deployed_prod/released`
(Flux reconciliation, resolved forward-only against whatever facts have
arrived, in any order). A webhook skips a step the workflow leaves out. Full
event-by-event table: `references/webhooks.md`.

`review add` on a `merged` or later task, or a `draft` one, is refused: file a
new task for the follow-up change (WL-REQ-1324).

**No PR, no webhook — close it by hand:** a task whose outcome is not code
(research, a decision, an ops change, a document) has no PR to drive the rest
of the lifecycle. Once the work is done, run `task complete` (→completed); it
is refused when the task has a pull request. A design task that wrote a
document closes on its own when `lode doc submit` submits that document. To
mark the work in progress first, use `task start` (ready→in_progress); it
refuses with a 422 if the task is already assigned to someone else's identity
("assigned to X; unassign first") — run `task unassign` first, then `start`.

A task with `childOf` children can't itself sit in `in_review` or any
delivery state. Its state follows its children, rolling up to `merged` or
`completed`, so `task set state merged` and `task complete` on a parent are
refused (WL-REQ-90).

## Edges

| Between | Types |
|---|---|
| task ↔ task | `childOf` (subtask), `buildDependsOn`, `specDependsOn` and `deployDependsOn` (the three kinds of `dependsOn`, `blocks` read from the far end; the first two hold a claim, `deployDependsOn` holds only the merge), `followUpTo` (spun out of), `duplicateOf` (same request, filed twice). A `dependsOn` row is one stored before the kinds and blocks like `buildDependsOn` (WL-REQ-1901). When to use each: the `lode:writing-docs` skill's "Choosing a dependency kind" |
| task → rule | `governedBy` (follows the newest version unless pinned) |
| spec → rule | Arrangement: rule, version, position, depth and section anchor |
| rule → rule | `refines`, `specDependsOn`, `constrains`, `conflictsWith`, `references`, `wasDerivedFrom`, `buildDependsOn`, `deployDependsOn`, `amends`, `supersedes` (new rule → old rule; `amendedBy`/`supersededBy` are read from the far end, never stored) |
| plan → rule | `covers`, resolved from the plan's document/section references at write time; the plan builds the whole rule |
| task → doc | `plan_doc` (the plan that minted this task), `about_doc` (the doc a review/design task concerns) |
| doc ↔ doc | `requires`, `wasDerivedFrom`, `blockedBy` (whole-plan ordering), `defers` (plan → a spec section it hands off) |

Full table with direction and set-by command: `references/entities-and-edges.md`.

## Rally

A `rally` is a task kind that carries no work of its own. Its dependency
edges name the tasks a person picked as the thing to finish now. Those tasks, plus
everything they transitively wait on, sort first in `lode work next` — ahead
of critical and priority, in both default and `--strict-focus` mode.

One rally is active per project. A draft rally is inert and there may be any
number of them; `lode task publish` is what activates one, and publishing a
second while one is active is refused.

```bash
lode task add --title "Ship the cockpit" --kind rally --draft
lode task block <rally> --by <task>     # name a member: that task blocks the rally
lode task publish <rally>               # activate it
lode project rally <project>            # its members, and which are still open
```

A rally is never handed out as work: `lode work next` skips it and `lode task
claim` refuses it by id. It also takes no `childOf` children, blocks nothing,
and carries no decision — the edges pointing at it are its whole content. No
plan mints one; a rally is assembled by hand.

## Decisions

Any task but a rally can pose questions that someone has to answer. A
`decision` task is the case where the questions are the whole task: it is
never handed out as work (`lode work next` skips it, `lode task claim`
refuses it by id), it moves by `lode task assign`, and answering its last
open row closes it to `merged` in the same write.

```bash
lode decision add <task> --key storage --question "Where does the index live?" \
    --type single_select --option Postgres --option S3
lode decision list <task>               # the questions it poses, in authored order
lode decision show <task>/<key>         # one question, its options, its answer
lode decision edit <task>/<key>         # reword, regroup or re-parent — unanswered rows only
lode decision resolve <task>/<key> --pick Postgres   # record the answer
```

Recording is terminal: an answered row is never written over or edited. To
change a call, pose another row.

## Creating and viewing

```bash
lode task add --title "..." --kind bug --priority high   # kind: feature, bug, chore, design, review, spike, decision, rally
lode task list                          # open tasks; --status for delivered/abandoned too
lode task show <id>                     # body, edges, blocked status, lease holder
lode task claim [<id>]                  # lease it, create its worktree
lode work next                      # claim the top-ranked ready task
lode task start [<id>]                  # ready->in_progress, no worktree/lease (e.g. a design/review call)
lode task submit [<id>]                 # in_progress->in_review, where the project's workflow has it
lode task set state merged <id>         # close landed work by hand; warns on stderr when no merge is found or a deliverable is unreported
lode task unassign [<id>]               # clear assignee (needed before `start` on someone else's task)
lode task block <id> --by <id>           # --stage spec|build|deploy (default build; deploy holds the merge only)
lode task unblock <id> --by <id>         # --stage names the kind to remove
lode task complete                      # non-code outcome (research, decision, ops): ->completed
lode task abandon
lode board                              # what the project page shows: past due, awaiting review, crew, open tasks
lode project rally <project>            # the active rally and its open members
lode show <ref>                         # any entity by id: task, doc, project
lode search <query>                     # rank docs, tasks and skills by meaning and by exact token;
                                        # --include-drafts/-plans/-retired widen it
lode diff <ref>                         # word diff between two versions of a rule, spec or plan
lode task timeline <id>                 # full history: states, PRs, CI, deploys

lode doc add --kind spec --slug <slug> --file <draft.md>   # kind: spec, plan
lode doc list --needs-planning     # accepted specs with a section no accepted plan covers
lode doc list --needs-execution    # accepted plans whose minted task set still has an open task
lode doc show <ref> --json        # body, sections, edges
lode doc todo <ref> --deps             # one spec's remaining work, recursively
lode doc progress                       # every spec in the project: how much exists, what moves it next
lode doc progress <spec> --json         # one spec: plans in blockedBy order, each task's stall reason, counts per reason
lode doc submit <id>
lode doc accept <id>
lode doc set owner <actor> <ref>        # owner-gated; move one document to another owner
lode doc transfer --from <actor> --to <actor>  # move every document one actor owns
lode doc reviewers add <actor>... <ref>  # owner-gated; keeps the reviewers already assigned
lode doc reviewers remove <actor>... <ref>  # owner-gated; an approved reviewer is locked
```

Every command also takes `--json`. Full command-by-command reference,
regenerated from the CLI itself so it can't drift: `references/commands.md`.

## Reviewing a document or a change

A human reviews at the desk: `lode review exec <review-id>` launches crit and
lands each finish as a round (`--focused` applies the guide's skims). An agent
works through the API: `lode review show <review-id> --json`, then `lode review
comment <review-id> --quote "…" --intent question|change_request|note --body
"…"` or `--thread <thread-id> --body "…"`, then `lode review approve
<review-id>`. On a task's change, open a thread with `--anchor
<repo>:<path>:<additions|deletions>:<line> --anchor-text "…"` in place of
`--quote`, and read the diff at the end of `lode review show <review-id>`
without `--json`. Neither needs a checkout: without one, both read the task's
pull request on GitHub. `lode review --help` lists the rest.

## Docs, briefly

A **spec is an arrangement of rules**. A rule has a stable number, a kind,
its own text, status and version history. The arrangement puts that rule at
a position, depth and anchor in the spec. A section reference names its
place in a document; the rule ref names the rule itself. Accepting a spec
accepts the draft rule versions it arranges.

Every rule has one kind (`lode rule set <ref> --kind <kind>`):

| Kind | Ref | Means |
|---|---|---|
| `requirement` | `WL-REQ-<n>` | a plan builds it once; a planning gap until an accepted plan covers it |
| `catalogue` | `WL-REQ-<n>` | a set of entries with one shape; a plan builds its entries |
| `invariant` | `WL-RULE-<n>` | binds every task in its project and is never finished |
| `definition` | `WL-RULE-<n>` | one term, one meaning, in one scope |
| `principle` | `WL-RULE-<n>` | a stance other rules `refine` |
| `capability` | `WL-RULE-<n>` | something people can do; the rules refining it build it |

All kinds share one counter, so `WL-REQ-<n>` and `WL-RULE-<n>` with one
number name the same rule. Output prints the infix of the rule's current
kind. A task is governed by its `governedBy` links plus every accepted
invariant in its project.

A **plan is governed by the requirements reached by its `covers` entries**. Its task prose
mints no rules. Acceptance mints tasks governed by those rules. Governance
follows the newest rule text unless pinned; reorganising a document does not
complete or rewrite those tasks. Coverage remains a query over plans and work.

Design work starts from rules (WL-REQ-1300). Find them with `lode search`
or `lode rule list --doc <spec-ref>`, read one with `lode show <rule-ref>`,
change them with `lode rule add`, `edit`, `link` and `supersede`, and touch a
spec only to change its arrangement (`lode rule arrange`, `unarrange`).

Read a spec with `lode show <ref> --inline` to include in-force amendments and
supersessions; `--version` selects a historical version. Accepted section
anchors remain stable. A plan's `covers` names rule refs, with document and
section refs as shorthand for the rules under them; a `covers` edge always
means the plan builds the whole rule, no levels. Use `spec` for new design
documents. Former ADRs, document edges, rule editing, governance, and refactor mechanics:
`references/specs-and-docs.md`.

Writing/revising a doc is itself an ordinary task (`kind: design`) that
closes on submission for review, not on acceptance. A plan's execution *is*
the task set minted when it's accepted — there's no container row above
them; "this plan's tasks" is a query, never something you create.

## Without the `lode` binary

When `command -v lode` fails and the Worklode MCP server is connected, pass the
same arguments to its `lode` tool and use the GitHub MCP tools in place of `gh`.
Replace the `work` commands with the session-key lease (WL-REQ-265): `task claim
<id> --worktree mcp:<session id>`, `task renew <id>`, `task submit <id>` or `task
block <id> --by <id>`, then `task release <id>`. `task start` takes no lease.

## Adding this to a project

Paste this into the project's `CLAUDE.md` so every session picks it up:

```markdown
## Work tracking

This project is tracked in Worklode. Work is claimed, not assigned — load
the `worklode` skill before filing or finding a task, and before creating or
reading a spec, rule, or plan.

Specs arrange rules. Plans and their tasks are governed by rules. These live in the
Worklode backbone. Read a spec with `lode show <ref> --inline`; change design
through its rules (`lode rule`); create a plan with `lode doc add`. When a
general-purpose planning skill says to save a design doc or plan under
`docs/` (`superpowers:brainstorming` and `superpowers:writing-plans` both
do), that path is a scratch buffer — the document is the `lode doc` row, and
nothing reads the file once the row exists.
```

## Reference index

| File | Load it for |
|---|---|
| `references/commands.md` | Every `lode` command and its flags, generated from the CLI |
| `references/entities-and-edges.md` | Full entity/edge grammar, exact state-machine transitions, soft-delete |
| `references/specs-and-docs.md` | Rule arrangements, versions, governance, document edges and coverage queries |
| `references/webhooks.md` | Which GitHub/Flux event does what, event-by-event |

Neighbours: **working-under-worklode** owns the in-worktree done/block/release
loop once you've claimed a task; **lode-secrets** owns task-declared
credentials.
