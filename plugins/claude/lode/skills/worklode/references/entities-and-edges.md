# Entities, edges, and the task state machine

Deep reference for the `worklode` skill. Load this when a question is about
*what a fact means or how it connects to another fact*, not about which
command to run (that's `commands.md`) or how documents version (that's
`specs-and-docs.md`).

## Entity catalog

| Entity | Id / key | What it is |
|---|---|---|
| Project | slug (`worklode`) | An umbrella over 1..n repos (`project_repos`). Unbounded; a project is inherently ongoing. |
| Milestone | `<PROJECT_KEY>-MILE-<n>` | An ordered container a project's tasks and deliverables hang off. `lode milestone`, `lode task list --milestone`. |
| Task | `<PROJECT_KEY>-<n>` (`WL-217`) | The unit of claimable work. Global sequence per project. |
| Rule | `<PROJECT_KEY>-REQ-<n>` for a requirement or catalogue, `<PROJECT_KEY>-RULE-<n>` for every other kind; any infix resolves by number | An independently versioned design rule, arranged into specs and governing plans and tasks. Its kind is `requirement` or `catalogue` (a plan builds it), `invariant` (binds every task in its project), `definition` (one term), `principle` (a stance other rules refine) or `capability` (something people can do, built by its refiners). |
| Doc | numbered per (project, kind), also addressable by slug | A spec arranges rules for reading; a plan is governed by the rules its work undertakes. |
| Deliverable | `<PROJECT_KEY>-DEL-<n>` | A thing the project ships (a service, a package) — never claimed or worked; state is derived from reported facts, not a status a human sets. |
| Actor | free text id | A human, agent, or service account. Carries `admin`, and since WL-SPEC-74 the Keycloak identity claims (`groups`, `email`) recorded at login. |
| Lease | numeric id | One worktree's claim on one task. At most one active lease per task and per worktree. Ending a lease (release/done/block/abandon/reopen) never itself changes task state. |
| Approval | `(entity_kind, entity_id, subject_revision)` | WL-REQ-124's one-table model of "does this need a sign-off". Rows come from GitHub PR review requests and from `lode approval add`/`request` (`awaiting → approved/rejected/changes_requested`). `lode approval decide` makes the same decision as the cockpit's Reviews form. |
| Project participant | `(project_id, actor_id, role)` | WL-REQ-123 "Project Crew" — role-labelled, visible before any task is claimed. At most one `is_lead` and at most one `is_deputy` row per project. `lode project crew`. |
| PullRequest | `(repo, number)` | GitHub facts ingested by the App webhook, optionally correlated to a task. |
| Artifact | numeric id | A built thing (`docker_image`, `pypi`, `git_tag`, `binary`). |
| Blob | content digest | Content-addressed file storage; attached to tasks via `lode task attach`. |
| Event | monotonic id | The append-only log everything above is derived from. Never deleted or compacted. `lode event tail --follow`. |

Tasks and docs are **soft-deleted**, never hard-deleted: `deleted_at`/`deleted_by`/`delete_justification` columns, `lode task delete`/`lode doc delete --justification`. Every event, edge, and artifact referencing a deleted row stays valid — `deleted_at IS NULL` is a filter, not a rewrite of history.

## Task state machine

```
draft → ready → in_progress → in_review → merged → deployed_dev → deployed_prod
                    ↑              ↓                      ↓             ↓
                    └──────────────┘                   released ←───────┘

ready / in_progress / in_review → completed   (non-code work)
```

Every pre-merged state can also go to `abandoned`; `merged`/`deployed_dev`/
`deployed_prod`/`released`/`completed`/`abandoned` can all be sent back to `ready` by
`reopen` (which requires a fresh claim — the old lease does not resurrect).

**A project's workflow narrows the diagram.** It is drawn for the built-in
workflow, which every project runs until it chooses its own. A project's own
workflow always has `draft`, `ready`, `in_progress`, `merged`, `completed` and
`abandoned`, with every arrow that leads into one of those six. It chooses only
the entries into the other four, from this list:

| State | Entries a workflow may allow |
|---|---|
| `in_review` | `in_progress → in_review` |
| `deployed_dev` | `merged → deployed_dev` |
| `deployed_prod` | `merged → deployed_prod`, `deployed_dev → deployed_prod` |
| `released` | `merged → released`, `deployed_dev → released` |

`ready → in_review` belongs to the built-in workflow alone. A move the workflow
leaves out is refused, and the message names the workflow. A task already in a
state its workflow drops stays there and leaves by the usual arrows.

- `lode project workflow <project>` shows a project's workflows and automations.
- `lode project set workflow <project> --file <json> --dry-run` checks a new
  version, and without `--dry-run` puts it in force; `--help` shows complete
  files. Every change opens a review task in the project.
- `lode project workflow <project> --before <event> --json` prints the version
  before a change, to write back when the change is undone. The review task gives
  the event number.
- `lode task add --workflow <name>` or `lode task edit <id> --workflow <name>`
  puts one task under another of its project's workflows; `--workflow ""` goes
  back to the default.

**Who drives which arrow,** where the workflow has it:

| Transition | Driven by |
|---|---|
| `draft → ready` | You: `lode task publish` |
| `ready → in_progress` | You: `lode task claim` / `lode work next` |
| `in_progress → ready` | You: `lode task stop` / `lode task release` |
| `in_progress → in_review` | **Webhook.** A GitHub `pull_request` `opened`/`ready_for_review` event on an `in_progress` task. You: `lode review add <task>` (opens a change review), or `lode task submit` / `lode work submit` (no review). |
| `ready → in_review` | You: `lode review add <task> --allow-ready`, in the built-in workflow only |
| `in_review → in_progress` | You: `lode task rework` (changes requested). Also a review round with an open `change_request` thread or a `changes_requested` verdict; the assignee is kept, with no lease. |
| `→ merged` | **Webhook.** `pull_request` `closed` with `merged: true` records the merge SHA; a later `push` event to the repo's default branch is what actually calls `ResolveDelivery`, forward-only, in commit-arrival order — not the merge event itself. |
| `→ merged` by hand | You: `lode task set state merged`, for landed work no webhook reports. It closes the task, then checks what the task declares and warns on stderr; no finding stops the close (WL-REQ-135). Run it in a clone that holds the task's branch, so it can find the merge and record it. |
| `merged → deployed_dev` / `deployed_prod` / `released` | **Webhook.** Flux `Kustomization` reconciliation events, resolved against the repo's configured `done_state` (`project_repos.done_state`; falls back to a package default). Deployment facts can arrive out of order — `ResolveDelivery` always advances to the *furthest* milestone the recorded facts support, never backslides. |
| `deployed_dev → deployed_prod` / `released` | Webhook, same resolver. |
| `→ completed` | You: `lode task complete`, for work whose outcome is not code. Refused when the task has a pull request. |
| `→ abandoned` | You: `lode task abandon` |
| terminal-ish → `ready` | You: `lode task reopen` (fresh claim required) |

`lode review add` refuses a `draft` task and a `merged` or later one; file a new
task for the follow-up change (WL-REQ-1324).

A **container task** — one with children — cannot itself sit in
`in_review`/`deployed_dev`/`deployed_prod`/`released`. Its state rolls up from
its children to `merged` or `completed`, and `lode task set state merged` or
`lode task complete` on a parent is refused (WL-REQ-90).

Leases are orthogonal to state: a lease says a worktree is occupied, and
nothing in the delivery pipeline (merge, deploy, release) touches it. Leases
end only via release, done, block, abandon, reopen, or the expiry sweep.

## Edges

**Task ↔ task** (`task_edges`, `(from_task, to_task, type)`):

| Type | Meaning | Set by |
|---|---|---|
| `childOf` | Decomposition — `from_task` is a subtask of `to_task` | `lode task parent` / `lode task decompose` |
| `buildDependsOn` | `from_task`'s code needs `to_task`'s code, so it cannot be claimed while `to_task` is open. `blocks` is the inverse and is never stored. A `rally` task's own `buildDependsOn` edges are its membership: they name what to finish now, and those tasks rank first in pickup. A rally is never a `to_task`. | `lode task block`, plan acceptance |
| `specDependsOn` | `from_task` cannot be designed or applied without what `to_task` decides. Blocks a claim the same way (WL-REQ-1901). | `lode task block --stage spec`, plan acceptance, `lode task escalate` |
| `deployDependsOn` | `from_task`'s deployed output needs `to_task`'s output running in the same environment. It holds the merge of `from_task`'s work and never a claim (WL-REQ-1901). The brief, `lode task blockers` and the task page show it as holding the merge. | `lode task block --stage deploy`, plan acceptance |
| `dependsOn` | The family of the three kinds above. No new row is stored under this name; one stored before the kinds blocks the same way. | nothing |
| `followUpTo` | `from_task` was spun out of the work on `to_task` | `lode task follow-up`, or `--follow-up-to` on `task add` |
| `duplicateOf` | `from_task` is the same request as `to_task`, which is the canonical one. A pointer only: it closes nothing, gates nothing, and moves nothing onto the canonical task | `lode task duplicate` |

When to use each dependency kind, and which waits are a human-only task instead,
is in the `lode:writing-docs` skill's "Choosing a dependency kind".

**Rule relationships:**

| From → to | Meaning |
|---|---|
| Spec → rule | An arrangement records a rule version, position, depth and section anchor. |
| Plan → rule (`covers`) | The requirements the plan builds. Each `covers` entry (a requirement ref, a `<doc>#sec-N` ref, or a whole-document ref) is resolved to requirements when the plan is written, skipping kinds a plan does not build, and stored as a `covers` edge from the plan to each. A direct ref to a non-requirement is refused. A `covers` edge always means the plan builds the whole requirement; there are no coverage levels. |
| Task → rule (`governedBy`) | Governing rule, linked by plan acceptance, by hand, or by the `Spec:` trailer gate. The link records the version at link time and follows the newest text unless pinned. Every accepted invariant in the task's project also governs it; that is derived when the task is read, never stored. |
| Rule → rule (`refines`, `specDependsOn`, `constrains`, `conflictsWith`, `references`) | Design relationships. `specDependsOn` means the subject cannot be applied without a fact or term the object states. An older edge of this kind may still read `needs`. Text references also produce derived `references` edges. |
| Rule → rule (`amends`) | The subject changes how the object is read without replacing it; `lode show --inline` folds it in. Documents do not amend or replace each other. |
| Rule → rule (`wasDerivedFrom`) | Lineage recorded after a split. |
| Rule → rule (`buildDependsOn`) | The subject's governed code needs the object's on main. Outside the context closure; a cycle is refused. |
| Rule → rule (`deployDependsOn`) | The subject's governed output needs the object's deployed first. Outside the context closure; a cycle, alone or with `buildDependsOn` edges, is refused. |
| Rule → rule (`supersedes`) | Runs from the new rule to the old rule it replaces, written only by a refactor (`lode rule supersede`). The old rule is withdrawn; its task links remain and resolve to live successors. `supersededBy` is the same fact read from the old rule's end, never stored. |

Read a rule's `arranged_in`, `governed_tasks` and `edges` with
`lode show <rule-ref> --json`. A task's `governed_by` shows its governing
rules, link-time and current versions, pins, and `resolves_to` successors.
Commands and editing constraints: `specs-and-docs.md`.

**Task → doc:**

| Column | Meaning |
|---|---|
| `tasks.plan_doc` | The plan whose acceptance minted this task (WL-REQ-174). Nullable — a task no plan authored carries none. |
| `tasks.about_doc` | The document a review or design task is *about* — set on review tasks minted at submission and design tasks minted at acceptance (WL-REQ-109). |

Nothing yet records the reverse — which task *authored* a new document
(`prov:wasGeneratedBy`, WL-SPEC-77) is asserted in `ns/concept.ttl` but has no
column or write path (WL-217). Don't assume it's queryable.

**Doc ↔ doc** (`doc_edges`, one row per directed edge, `from_doc`/`from_anchor`
→ `to_doc`/`to_anchor` or `to_external` for a reference this backbone can't
resolve):

| Type | Direction / meaning |
|---|---|
| `requires` | Dependency between docs. |
| `wasDerivedFrom` | Provenance: this doc grew out of that one. |
| `blockedBy` | Orders whole plan *documents* (never section-scoped): stored from the later plan to the earlier one, read back from the earlier plan as `blocks`. |
| `defers` | Plan → spec section the plan hands off, with the document expected to cover it (`lode doc link --defers`, WL-REQ-204). |

`covers` is a row in the same `doc_edges` table, but points at a rule
(`to_rule`) rather than a document: see plan → rule in the rule-relationships
table above. `implements` (a component's code → a rule) is not a `doc_edges`
type: it is observed in the graph from `.worklode/implements.yaml`.

`lode doc list --needs-planning` / `--needs-execution` are standing queries
over the edges above, not stored flags. `--bare-superseded` reads rule edges
instead — withdrawn rules with no `supersedes` edge pointing at them — see
`specs-and-docs.md`.

## Webhooks in one paragraph

GitHub App and Flux webhooks are HMAC-signed and land in `internal/hooks`.
They only ever *record facts* (a PR opened, a check ran, a Kustomization
reconciled) and then call the one place lifecycle rules live —
`Transition` for the single `in_progress→in_review` jump, `ResolveDelivery`
for everything from `merged` onward. See `webhooks.md` for the event-by-event
table.
