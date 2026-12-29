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

No status arrives, so merges wait once the status is required. When Worklode is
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
