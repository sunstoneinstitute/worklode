# GitHub setup: merge queue and auto-merge

How a repo worked by lode workers is configured so a PR lands the moment its
checks pass, with no human merging or rebasing it. Worklode itself is the
worked example; the horndb section at the end says what differs there.
`/lode:setup-merge-queue` in the lode plugin walks these steps for any repo.

## Why

Measured over the PRs opened between 2026-08-24 and 2026-09-04:

- Every merge and every rebase was done by hand by one person.
- A third of worklode PRs waited more than an hour after their checks went
  green. The median wait after green was 8 minutes, p90 was 5 hours.
- A PR whose files overlapped a PR that landed first took 8 times longer to
  merge (median 5.2 h against 0.6 h). Hand-rebasing several PRs in one
  sitting then cancelled each other's CI runs.

A merge queue removes both waits: the worker arms auto-merge when it opens
the PR, GitHub builds each queued PR on top of main, and merges it when the
checks pass.

## The three pieces

1. **Repo setting: allow auto-merge.** Without it `gh pr merge --auto` is
   refused.
2. **Ruleset on `main`: required status checks plus a merge queue.** Required
   checks are what auto-merge waits for. The merge-queue rule is what makes
   the merge itself sequential and rebased.
3. **Workflow: run the checks on `merge_group` events.** The queue builds a
   synthetic ref and waits for the same check names to report on it. A
   workflow that only triggers on `pull_request` never reports, and the entry
   times out.

The worker's side is one command after `gh pr create`: `gh pr merge --auto
--squash`. The `done` skill, the `lode-worker` agent and the
`working-under-worklode` skill all say so.

## Order of operations

Both ruleset rules wait for the workflow change: the required check is the
`checks` job that change adds, and the merge-queue rule needs `merge_group`
support on `main`, or the first queued PR sits until the check timeout. So:

1. Enable auto-merge on the repo.
2. Land the workflow change (this is what the PR for WL-659 does).
3. Add the required-status-checks and merge-queue rules in one `PUT`.

## Commands

All of these need repo admin.

### 1. Allow auto-merge

```bash
gh api -X PATCH repos/sunstoneinstitute/worklode -F allow_auto_merge=true
```

### 2. The workflow

`.github/workflows/pr-checks.yml` has four parts that the queue relies on:

- `on.merge_group.types: [checks_requested]` next to `pull_request`.
- The `concurrency.group` falls back to `github.ref` when there is no PR
  number, so queued entries do not cancel each other.
- The `triage` job's first branch: on a `merge_group` event it sets
  `trusted=true`, `code=true`, `run=true` and exits. There is no PR
  payload to read file lists or author association from, and every PR in
  the group already passed these checks on its own. It sets `run=false`
  instead when the entry's tree equals the PR head's tree, a
  `pull_request` run on that head passed with no job skipped, and no
  `NEW` migration is present. Skipped jobs satisfy `checks`.
- The `checks` job at the end: `if: always()`, needs every other job, and
  is the one check the ruleset names.

The `spec-gate` job is one of the jobs `checks` needs. It skips merge-queue
builds, which carry no PR body. On a pull request that changes a path in the
`[gate]` table, it fails unless the PR body or a commit message carries a
trailer naming a rule, `Spec: WL-REQ-<n>`, or `Spec: none <reason>`
(WL-REQ-7). A section value such as `Spec: WL-SPEC-72 sec-4` fails and names
`lode show WL-SPEC-72#sec-4`, which prints the rule ref to cite.

### 3. The ruleset

Worklode's `main` ruleset is id `19780760` ("protect main"). Find another
repo's with `gh api repos/<owner>/<repo>/rulesets`. The `PUT` replaces the
whole rule list, so the file below carries the existing `deletion` and
`non_fast_forward` rules too.

The only required check is the `checks` job at the end of the workflow. It
has `if: always()`, needs every other job, and passes when each of them
either succeeded or was skipped by its own `if:`. Requiring the conditional
jobs directly (the docs-only skip, the code-scoped Go jobs) leaves
a PR blocked whenever one of them never reports.

The bypass entry lets repository admins push to `main` directly, which
keeps the small direct commits this repo also carries working. A PR with
auto-merge armed always goes through the queue regardless of who opened it.
Remove the entry to make the queue mandatory for everyone.

```bash
cat > ruleset.json <<'EOF'
{
  "name": "protect main",
  "target": "branch",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["~DEFAULT_BRANCH"], "exclude": []}},
  "bypass_actors": [
    {"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}
  ],
  "rules": [
    {"type": "deletion"},
    {"type": "non_fast_forward"},
    {"type": "required_status_checks", "parameters": {
      "strict_required_status_checks_policy": false,
      "do_not_enforce_on_create": false,
      "required_status_checks": [{"context": "checks"}]}},
    {"type": "merge_queue", "parameters": {
      "merge_method": "SQUASH",
      "grouping_strategy": "ALLGREEN",
      "max_entries_to_build": 5,
      "max_entries_to_merge": 5,
      "min_entries_to_merge": 1,
      "min_entries_to_merge_wait_minutes": 0,
      "check_response_timeout_minutes": 60
    }}
  ]
}
EOF
gh api -X PUT repos/sunstoneinstitute/worklode/rulesets/19780760 --input ruleset.json
```

`strict_required_status_checks_policy` stays false: the queue already
rebuilds on top of `main`, so requiring the PR branch itself to be current
would only force the rebase round-trips the queue exists to remove.
`SQUASH` matches how PRs have been landing (`<title> (#N)` commits).

## The deploy order status

Worklode posts a commit status named `worklode/deploy-order` (WL-REQ-1901). It
is `pending` while a `deployDependsOn` edge holds the merge, and its description
names the tasks it waits for. Otherwise it is `success`, also when the pull
request belongs to no task. In every repo of a Worklode project, Worklode posts
it on:

- the head commit of every open pull request
- the merge queue commit of a pull request, where a pull request of the same
  repo that is ahead in the queue counts as merged

A pull request Worklode has no `pull_request` delivery for gets no status on
either commit, because Worklode cannot tell which task it belongs to. This
happens when it was opened before the repo was added to the project. Any later
`pull_request` event, such as an edit of its title or a new commit, fixes it.

Worklode checks every 10 seconds which statuses have to change. After a failed
post it tries again, waiting at most 10 minutes between tries. The GitHub App
needs `Commit statuses: write` and the `Merge group` event.

**The status is advisory. Do not make it required in any ruleset until WL-1792 is
done.** `admin-cluster` and `provisioning` do not report their deploys
correctly yet, so the status can turn to `success` before the prerequisite is
deployed.

`gh pr checks --watch` waits for a pending status, required or not. Add
`--required` to wait only for the checks the ruleset names.

### Making it required

This is a ruleset change per repo, and a person makes it. Before the change:

1. WL-1792 is done.
2. The status has been seen turning from `pending` to `success` on real pull
   requests of the repo, and arriving on a merge queue commit.
3. Every open pull request of the repo has the status, including those that
   belong to no task.
4. The merge queue's `grouping_strategy` is `ALLGREEN`, as in the ruleset above.
   Each queue commit answers for its own pull request only.

Then add the status to `required_status_checks` in the ruleset file above and
send the `PUT`:

```json
"required_status_checks": [{"context": "checks"}, {"context": "worklode/deploy-order"}]
```

### When Worklode is down

No deploy order status arrives, so merges wait once it is required. When Worklode is
back, it posts the statuses of the pull requests and queue commits it knows
about. GitHub does not send again the webhooks Worklode missed, so a commit
pushed or queued during the outage still has no status. For each one, either:

- redeliver the missed `pull_request`, `merge_group`, `push` or
  `deployment_status` delivery from the App's settings, under **Advanced >
  Recent Deliveries**, or
- push to the pull request again, or take it out of the queue and queue it again.

To merge while Worklode is down, a repository admin does one of these:

- Merge the one pull request past the rules: `gh pr merge <n> --squash --admin`.
  The admin first checks the task's `deployDependsOn` edges by hand.
- For a long outage, take `worklode/deploy-order` out of
  `required_status_checks` with the same `PUT`, and put it back afterwards.

## The review status

Worklode posts a second commit status, `worklode/review`, in the repos of a
project whose `review_gate` setting is `advisory` or `enforce` (WL-REQ-1777). It
goes on the head commit of every open pull request and on every merge queue
commit. Under `advisory` it is always `success`. Under `enforce` it is:

| Status | When |
|---|---|
| `pending` | nobody has decided yet, the change moved since the last verdict, a person must approve too (also after a person asked for changes and the author pushed), or the pull request is a draft |
| `failure` | the reviewer or a person asked for changes, or a change request is open |
| `success` | the change is approved at exactly these commits and base branches |

Under `enforce`, Worklode also lands approved pull requests into the default
branch: it puts them in the merge queue where there is one, and merges them
otherwise. While other required checks are still running it turns on auto-merge,
but only where the ruleset requires `worklode/review`. Auto-merge stays on after a
push, and only a required status stops the new commits.

Use a merge queue together with the gate. Without one, a change that is approved has to
be rebased when another change to the same code merges first, and the new commit needs a
new approval.

A pull request that is approved and does not merge says why in `lode review
show`, for example that it has merge conflicts. Worklode tries again after a push
or within 10 minutes. When somebody turned off auto-merge, or the pull request left
the merge queue, it says so too, and Worklode does not land that commit again: turn
auto-merge on or queue it on GitHub, or push a fix.

### Changes of an unattended run

An unattended run merges its own changes, so while a run holds a task Worklode
lands nothing of it, and `lode review show` says so. Under `enforce` the server
gives the run leave to merge only when the gate has approved the change at the
run's commit, also in a repo whose ruleset does not require `worklode/review`.

What the run's own rules leave to a person needs a person at the gate too, so the
reviewer agent's approval does not land it. The review lists these reasons, each
with the number of the run. Until the run has said whether its rules leave a commit
to a person, the gate asks for one. What a run said last goes on counting when
somebody else pushes, until a person approves the change or another run has judged it.

A person is needed as well when:

- a failed deploy to dev held the change as the run ended, or the run could not see
  what people asked for on GitHub;
- the runner died, so nobody knows what it pushed last;
- the reviewer agent has asked for changes in a row more often than a run may repair one
  change. No run goes on with it then until a person asks for changes.
- somebody who may write to the repository has requested changes on GitHub. That ends when
  they approve there, when their review is dismissed, or when a person approves in
  Worklode after it. A push does not end it. This holds only the pull requests of a run.

Once the run has handed the change over, or is over, Worklode lands it like any
other as soon as it is approved. A finished change that waits only for its review
can also be merged by a later run. `lode run report` says whose review each
change waits for.

### App permissions

The gate needs these repository permissions of the GitHub App. An organization
owner approves the change after it is saved in the App's settings.

| Permission | For |
|---|---|
| Commit statuses: write | posting the status |
| Pull requests: write | reading pull requests and their files, auto-merge |
| Contents: write | merging, and reading diffs |
| Merge queues: write | queueing, unqueueing, and the `Merge group` event |
| Workflows: write | merging a pull request that changes `.github/workflows` |

The events are `Pull request`, `Pull request review`, `Merge group` and `Push`. To see
what the installation has:

```bash
gh api orgs/<org>/installations --jq '.installations[] | {app_slug, permissions, events}'
```

When GitHub refuses the statuses of a repo, Worklode logs `review gate: post
failed` and tries again, waiting at most 2 minutes between tries. Other repos go
on. A refused merge is in the event log as `pr.merge_result`, with GitHub's message.

### Merge queue entries

A merge queue commit contains its own pull request and every one ahead of it, so
its status is the worst of theirs:

- It is `success` once all of them that have not landed are approved, each at the
  commit that was queued.
- It is `pending` while one of them waits for a decision, or is not known to
  Worklode yet. GitHub drops the entry after `check_response_timeout_minutes`.
- It is `failure` when one of them was rejected, closed, or pushed to since it was
  queued. GitHub then takes the failed entry out and builds the ones behind it
  again.

When a pull request that Worklode queued loses its approval, Worklode takes it out
of the queue. It leaves one that somebody else queued, and the status holds it.
Entries that were in the queue before the gate was turned on get a status too.

### Making it required

Do this only once the repo's owner has said so. A repository admin makes the
change, per repo. Before it:

1. The App has the permissions above.
2. `review_gate=advisory` has run on real pull requests, and the descriptions
   were right.
3. `review_gate=enforce` is set, and every open pull request has the status. Under
   `advisory` a required status holds nothing.
4. Where there is a merge queue, the status has been seen on a merge queue commit.

Then add it to `required_status_checks` in the ruleset, with the id of Worklode's
GitHub App as its source. Without the id, anyone who can write commit statuses can
post a success:

```json
{"context": "worklode/review", "integration_id": <app id>}
```

To undo it, take the status out of the ruleset first. With `review_gate=off`
Worklode posts a success on every open commit it held, and nothing on commits that
come later, so a status that is still required would block those.

### When Worklode is down

No review status arrives, and the ways to merge are the ones under "When Worklode
is down" above. When it is back, it reads the open pull requests and the merge
queue of the gated repos from GitHub, then every 3 minutes, so nothing has to be
redelivered.

## Checking it works

```bash
gh api repos/sunstoneinstitute/worklode --jq .allow_auto_merge
gh api repos/sunstoneinstitute/worklode/rulesets/19780760 --jq '[.rules[].type]'
gh pr view <n> --json autoMergeRequest,mergeStateStatus
```

A PR in the queue shows `mergeStateStatus: "BLOCKED"` until its group
builds, and a `PR Checks` run with event `merge_group` appears under
Actions. `lode task timeline <id>` shows the same `ci` and `landed` events it
always did; nothing on the lode side changes.

## What still needs a person

A PR the queue cannot rebase cleanly is dequeued with a conflict. Nothing
retries it yet: the worker has already released the lease, so the PR sits
until someone rebases it. The follow-up is server-side, since the
`pull_request` webhook already carries the mergeable state: mint a rebase
task for the worker the way `doc-lifecycle` mints review tasks.

## horndb

Same three pieces. Its `main` ruleset is id `17377439`. `ci.yml` needs the
`merge_group` trigger and a `gate` branch that treats the event as trusted
(the existing one only trusts non-`pull_request` events by name, so a
`merge_group` event falls into the code-owner check with an empty author and
skips the build). Its concurrency group is already keyed on `github.ref`.
It also needs an aggregating `checks` job like the one above, and that is
the one check its ruleset names.
