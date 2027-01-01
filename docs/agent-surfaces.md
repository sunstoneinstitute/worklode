# Agent surfaces: keeping instructions in sync with the CLI

An *agent surface* is any file an agent loads as instructions rather than as
prose. Most of them hardcode `lode` invocations, so a renamed command or a
dropped flag rots them silently — the CLI still builds, the tests still pass,
and the next agent follows instructions that no longer work.

This is the register of those surfaces, the checklist for when the CLI changes,
and the rules for adding and retiring skills.

## The register

| Surface | Path | Audience | Generated |
|---|---|---|---|
| Root instructions | `CLAUDE.md` (`AGENTS.md` is a symlink to it) | every agent working in this repo | no |
| Worklode entry instructions | `.worklode/agent-instructions.md`, read through root `CLAUDE.md` and `AGENTS.md` pointers | every supported harness | managed block refreshed by `lode install` |
| Command-package pointer | `internal/cmd/CLAUDE.md` | agents editing the CLI | no |
| Marketing site accuracy guide | `www/CLAUDE.md` (`www/AGENTS.md` is a symlink to it) | agents editing `www/` | no |
| Repo-development skills | `.claude/skills/*/SKILL.md` | agents changing this repo | no |
| Path-scoped rules | `.claude/rules/*.md` | agents editing the files each rule's `paths:` glob names | no |
| Shipped plugin, Claude | `plugins/claude/lode/skills/*/SKILL.md`, `plugins/claude/lode/agents/`, `.claude-plugin/marketplace.json` | `lode` users on Claude Code | no — **source of truth** |
| Shipped plugin, Codex | `.agents/plugins/marketplace.json`, `plugins/claude/lode/.codex-plugin/plugin.json` | `lode` users on Codex | yes — `scripts/sync-codex-marketplace.py` |
| Task pane mod, Claude Code only | `plugins/claude/lode-pane/hooks/` | `lode` users on Claude Code who turn the mod on | no — **not in the Codex mirror** |
| `worklode` orientation skill's command catalog | `plugins/claude/lode/skills/worklode/references/commands.md` | `lode` users, on demand | yes — `go test ./internal/cmd -run TestCommandReference -update-command-ref` |
| Org onboarding | `sunstoneinstitute/claude-plugins` → `plugins/sunstone-dev/skills/worklode-onboarding/SKILL.md` | any Sunstone repo adopting Worklode | no — **and out of this tree** |
| Agent host scripts | `.github/agent-host/supervisor.sh`, `.github/agent-host/poke.sh` | the unattended sessions on hel01 | no |

Three of these need care beyond ordinary editing.

**The Codex mirror is generated.** Edit the Claude JSON; `sync-codex-marketplace.py`
regenerates the rest, and `--check` runs in pre-commit and in `_lint.yml`. Details
in the `worklode-lode-plugin` skill.

**The task pane runs `lode` from TypeScript (WL-REQ-1933).** `TestAgentSurfaces`
reads markdown, not the pane's hooks, so this list is the check. The pane only
reads (WL-RULE-1941), and runs these commands:

- `git config --worktree --get worklode.task-id`
- `git rev-parse --verify <branch>`
- `lode diff <rule> --from <version> --to <version>`
- `lode doc progress --json`
- `lode doc progress <spec> --json`
- `lode doc show <plan> --json`
- `lode project list --json`
- `lode show <rule> --json`
- `lode status --json`
- `lode task brief <id> --json`

Its actions menu (WL-REQ-1964) fills the prompt with `/lode:start-agent-loop
<plan>` and `/lode:next <id>`, and with a request to run `lode doc accept
<plan>`. Renaming either slash command or that subcommand breaks the menu.

**The command catalog is generated, straight off the cobra tree.**
`TestCommandReference` (`internal/cmd/commandref_test.go`) re-renders it from
`newRootCmd()` and fails the diff if the checked-in file disagrees, so it runs
under `make test` on any PR that touches a command or a flag — unlike
`TestAgentSurfaces`, which only catches an invocation that stopped resolving,
this one also catches a command that went missing from the catalog. Add a
command or a flag, then `go test ./internal/cmd -run TestCommandReference
-update-command-ref` before committing.

**`lode doc derive`, `lode task derive` and `lode rule derive` (WL-REQ-1860)** are
catalogued in `references/commands.md` by the generator above. They take
`[<ref>...]`, `--project`, `--status`, `--kind` (not on `rule`), `--all`,
`--dry-run`, `--diff`, `--classify`, `--reclassify`, `--stats` (WL-REQ-1859, the
classification quality report) and `--json`. No skill or other surface names them yet.

**`lode doc progress <spec> [--json]` (WL-REQ-1963)** reads one spec for the
caller: its plans in `blockedBy` order, each task's stall reason (WL-REQ-1962),
PR number and blocker, and the count per reason, from `GET
/api/v1/docs/{id}/progress`. The `worklode` skill and its
`references/specs-and-docs.md` name it. Without a spec it prints the whole
project, as before.

**`lode rule referrers <ref> [--json]` (WL-REQ-1974)** lists what points to a
rule, one entry per edge, from `GET /api/v1/rules/{id}/referrers`. `substantive`
marks the entries that make a new version of the rule substantive (WL-REQ-1665),
by the query the accept gate runs. The `writing-docs` skill, the
`working-under-worklode` skill and the `worklode` skill's
`references/specs-and-docs.md` name it.

**`lode event tail` without `--follow` (WL-REQ-1921)** prints the newest
`--limit` events (at most 200), oldest first, from `GET /api/v1/events?latest=true`.
With `--after <id>` it pages forward from that id as before. `--json` carries
`next_after`, the newest id examined, so `lode event tail --limit 1 --json` gives
the head. The `lode-pane` plugin reads it that way.

**`lode event tail --follow` (WL-REQ-1920)** reads through the local event bus
`lode-eventbus` (WL-REQ-1922), starting it when none answers. `--type`,
`--project`, `--task` and `--after <event id>` narrow what the bus sends.
Without `--after` it prints only new events. It refuses `--since` and `--limit`.
`--json` prints NDJSON: one event with its `attribution` per line. When the bus
closes the connection the command exits non-zero, and its stderr names the last
event id it delivered, so a supervisor restarts it with `--after <id>`.
`--project` and `--task` need `--follow`. The `worklode` skill's
`references/entities-and-edges.md` names the command.

**`lode` exits with one code per failure class (WL-REQ-1965).** Scripts and the
`lode-pane` plugin's degradation lines (WL-REQ-1942) read the code, never the
error text, so a code is a contract: it never changes meaning, and a new class
takes a new code.

| Code | Class | Meaning |
|---|---|---|
| 0 | | success |
| 1 | `other` | any failure not named below |
| 2 | `usage` | unknown command, flag or argument, caught before any request |
| 3 | `unauthenticated` | the server answered 401 |
| 4 | `forbidden` | the server answered 403 |
| 5 | `not_found` | the server answered 404 |
| 6 | `conflict` | the server answered 409 |
| 7 | `unreachable` | no response (connection error, DNS, timeout), or 502, 503, 504 |
| 8 | `server_error` | any other 5xx |

A command that hands the terminal to another program, such as crit under `lode
review`, exits with that program's code unchanged. With `--json`, a failure's
last stderr line is `{"error":{"class":"<class>","status":<http status or
0>,"message":"<text>"}}`.

**The agent host scripts are instructions by another route.** `supervisor.sh`
does not merely invoke `lode`: it reads
`plugins/claude/lode/skills/start-agent-loop/SKILL.md`, strips its frontmatter,
and hands the body to a model as its opening prompt. Moving or renaming that
skill, or changing the `$ARGUMENTS` placeholder it substitutes, breaks the
agent host silently — the session still starts, it just has nothing to do.
`poke.sh` hardcodes `lode work listen` and the filter vocabulary it shares
with the skill (`--project`, `--kind`, `--strict-focus`); a flag that leaves one
side has to leave the other. `TestAgentSurfaces` sees the `lode` invocations in
both, but not the skill path, so that one is on you.

**The onboarding skill lives in another repository.** It walks a repo through
`lode login`, `lode project`, `.worklode/config.toml` and `lode install`, so it
breaks on exactly the changes this repo makes and nothing here can see it. Its
frontmatter carries a `lode-cli-version:` stamp naming the CLI release it was
last checked against; bump the stamp whenever you touch it.

`lode install` writes lifecycle bindings with the sibling binaries
`lode-hook <event>` and `lode-statusline`. The old subcommand spellings were
removed with the WL-319 shim cleanup; `lode install` still recognises them in
existing settings files so upgrades replace pre-split bindings. For Claude
Code, install sets `OTEL_METRICS_INCLUDE_REPOSITORY=true` (WL-REQ-36). The OTel
exporters, endpoints and headers come from MDM-managed settings; install
removes the exporter variables, `worklode.*` resource attributes and
`otelHeadersHelper` that earlier installs wrote.

`lode install` writes the shared Worklode block to
`.worklode/agent-instructions.md` and adds a plain-language read instruction
to root `AGENTS.md` and `CLAUDE.md` when missing. Symlinked root files share
one pointer. Commit the shared file and the root pointers together so clones
and new worktrees inherit them. Installation from a linked worktree updates
the main checkout; existing worktrees receive these tracked changes through
their normal branch updates.

Upgrades remove legacy Worklode blocks from the root instruction files and
`CLAUDE.local.md`, preserving personal prose. An import-only `CLAUDE.local.md`
created by the old installer is removed. Uninstall strips the shared managed
block, preserves any other prose, and leaves the conditional root pointers.
The install JSON's `instructions.shared_md` reports the shared block action;
`agents_md` and `claude_md` report pointers in `AGENTS.md` and `CLAUDE.md`.

## Connecting clients to `/mcp`

Hosts and ingress per environment are in `docs/mcp-connectors.md`. Login uses
the static OAuth client `worklode-mcp` (WL-REQ-1840), so no token is minted.

### Claude Code

Put this in the project's `.mcp.json`. For dev use
`https://worklode.dev.sunstoneinstitute.ai/mcp`; for prod use the mesh URL.

```json
{
  "mcpServers": {
    "worklode": {
      "type": "http",
      "url": "https://worklode.sunstone.internal/mcp",
      "headers": { "Worklode-Tools": "cli" },
      "oauth": { "clientId": "worklode-mcp", "callbackPort": 33418 }
    }
  }
}
```

The `Worklode-Tools: cli` header lists only `lode` and the three project
tools (WL-REQ-1864); leave it out to list every tool. Any other value answers
`invalid` with HTTP 400 on every request. claude.ai and Cowork cannot set
headers and get every tool.

Without the `lode` binary, root `CLAUDE.md`, the `worklode` and
`working-under-worklode` skills and the `lode-worker` agent send the agent to the
`lode` tool, the GitHub MCP tools, and the session-key lease (WL-REQ-265,
WL-REQ-1862). Keep those four in step. They name `task claim --worktree
mcp:<session id>`, `task renew`, `task submit`, `task block --by` and `task
release`, which `internal/cmd/remote.go` marks remote.

Run `/mcp` in Claude Code and choose Authenticate. The browser opens the
Worklode login, then the consent page; Allow returns to the loopback callback
on port 33418.

### claude.ai and Cowork

Add a custom connector with URL `https://mcp.sunstoneinstitute.ai/worklode/mcp`
and OAuth client ID `worklode-mcp`, with no client secret. The URL is the
public ingress, but the login and consent pages are served from the mesh host
`worklode.sunstone.internal`, so the browser completing the connection must be
on the mesh.

The MCP server's tools are registered with `addTool` in the `internal/mcp`
feature files. `wantTools` in `internal/mcp/tools_test.go` transcribes the
WL-REQ-1824 table, and `TestToolsListMatchesTable` fails when `tools/list`
disagrees with it, so adding or dropping a tool means changing that rule first.

For scripts, a minted `wl_` token still works as
`"headers": { "Authorization": "Bearer ${WORKLODE_TOKEN}" }`. Never commit it.

## Deciding an approval

`lode approval decide <id> --verdict approve|request_changes|reject [--revision <version>] [--note "…"]`
calls `POST /api/v1/approvals/{id}/decide`, which makes the same decision as
the cockpit's Reviews form (WL-REQ-1608). `--note` says why, and the server
refuses `request_changes` and `reject` without one (WL-REQ-1847). An editorial
or deliverable sign-off also needs `--revision`, the version the approver read;
`lode approval list` prints it in the REVISION column. An impact review cannot
be decided before its note is written, which only a browser session does.
The answer names the project a decision created, `promoted_to` in `--json`. The
MCP tool `approval_decide` takes the same `revision`. A token whose
groups were synced more than 24 hours ago cannot decide a row that needs a
group; the refusal says to run `lode login` or reconnect the MCP connector.
A task-scoped token cannot decide at all.

`lode approval add` on a deliverable that a review flow governs holds up its
publishing until the sign-off is given, on this version and every later one.
Only the project's Crew and an administrator may add one there. An unknown
`--actor` is a 422. `--role` completes to the roles the flow uses, and the
answer names them. Without `--lane`, on every kind of entity, the same role or
person again is a 200 with the row already there, and another one is a 201 with
a row and a lane of its own (`by-hand/role:<role>`, `by-hand/person:<actor>`). A
named lane that already asks somebody else on that version is a 409.
`lode approval withdraw <id> --reason "…"` calls
`POST /api/v1/approvals/{id}/withdraw` and takes such a sign-off back on every
version. It is for whoever asked for it, the project's lead or deputy, and an
administrator. A sign-off of the flow, an impact review and one that was given
are refused with a 409, and so is one that was refused, on that version: the
next version asks for it again, and there it can be withdrawn.

`scripts/require-approval.sh <kind> <id> <revision> <role>` reads
`GET /api/v1/approvals?state=all` for the production release. It passes when
every approval of that revision is given and one of them asked for that role,
from somebody other than the person who filed it. An approval that does not say
who gave it does not count.

## Reviewing a document or a change

`lode review` drives a document or change review over `/api/v1/reviews` (WL-REQ-1775):
`add <doc-ref|task-id> [--base-ref <sha>] [--reason "…"] [--allow-ready]`, `list [--mine] [--open]`, `show <review-id> [--json]`,
`comment <review-id> --quote "…" --intent question|change_request|note --body "…"`,
`comment <review-id> --thread <thread-id> --body "…"`, `resolve <thread-id>`,
`approve <review-id> [--focused]`, `set verdict changes_requested <review-id> [--focused]`,
`guide <review-id> [--focused] [--json]`, `set guide <review-id> [--file <guide.json>] [--overview "…"]`
(the author's proposal, with the change's diff attached; refused skims are listed),
`submit <review-id>` (author round at the document's current version) and
`wait <review-id> [--after <seq>] [--timeout <s>]` (one JSON envelope, or
nothing on timeout). `--quote` must occur exactly once in the document's
current text, the rendered body for a spec. On a change review,
`comment --anchor <repo>:<path>:<additions|deletions>:<line> [--anchor-text …]`
opens a thread on a line, `submit` posts HEAD and re-anchors the open threads
(one stage line per thread on stdout), and `show` prints the raw diff, from the
checkout or else from GitHub. Where the project has a review gate, a verdict
covers commits (WL-REQ-1777). `show` remembers the pull request commits it
printed, one file per review in `~/.cache/worklode/reviews/`, and fails without
remembering them when a pull request was pushed to while it read the diff. `approve` and `set verdict` send
those, and are refused when a pull request changed since. When `show` was not run
on the machine, as in the MCP `lode` tool, they cover the commits Worklode has
now. Stderr names the commits either way. `show` prints the guide (or "no guide", or STALE) before the
threads and `--json` embeds it. The `worklode` skill's "Reviewing a document or a change" section names
`exec`, `show --json`, `comment` and `approve`.

`lode doc show <ref> --anchors <map> [--out <file>]` is the document side of the
crit bridge (WL-REQ-1776). It writes the body exactly as the server returns it
to `--out` (stdout when omitted) and a sidecar to `<map>`:
`{"doc": <id>, "version": <n>, "lines": [{"from", "to", "byte_offset", "anchor", "heading"}]}`.
Lines are 1-based and inclusive, runs are contiguous, `byte_offset` is the UTF-8
offset of the run's first byte, and each section heading is its own run with
`heading` true. Text before the first section has an empty anchor. The document
copy is never read back. The sidecar is. The flag is exclusive with `--version`
and `--editable`.

`lode review import --review <id> [--anchors <sidecar>] [--heads <file>] < result.json` is
crit's `on_finish_*` hook target (WL-REQ-1776). It reads crit's finish payload
on stdin, saves it as `finish.json` beside the sidecar (the temp directory
without one) so a failed import can be re-run from it, and posts one reviewer
round with `client = crit`: the verdict from the payload's `approved`, `focused`
from `LODE_REVIEW_FOCUSED=1`, one thread with no intent per unresolved line
comment (the server classifies it, WL-REQ-1885), and review- and file-level
comments as the round's overall note. A document review needs `--anchors`:
heading lines are trimmed off a span and a span crossing a section is split.
Comments whose anchor already has a thread are skipped, so re-running is safe.
On a gated change the round covers the commits in `--heads`, else the ones
`lode review show` or `exec` last showed. It is refused when a pull request
changed since, or when the checkout is at none of them, and on a gated change with
several pull requests: crit shows one checkout, and a verdict covers them all.
Stdout is one line naming the round and the counts; trimmed, split and folded
comments are named on stderr.

`lode review exec <id> [--focused] [--worktree <dir>]` is the human desk
(WL-REQ-1776): it launches crit with `HOME` set to a fresh temp directory
holding a `.crit.config.json` copied from the user's, with `author` set to the
caller and both `on_finish_*` hooks set to `lode review import --review <id>`
(plus `--anchors` for a document, and `--heads` for a gated change, naming the
desk's `heads.json`). A document is written there with `lode doc
show --anchors` and crit runs on the copy; a change runs `crit` in its
worktree, which must hold no `.crit.config.json` or `.crit/hooks/`. The worktree
must be on the task's branch, and at the pull request's commit on a gated change
or a pull request with no task. A gated change with several pull requests is
refused, with the commands that review it. `--focused` sets `LODE_REVIEW_FOCUSED=1` for the hook. On
exit it prints the rounds that landed, or how to re-run the import from the
desk's `finish.json`. `lode doctor`'s `crit` row warns when crit is missing or
not at the tag in `internal/review/critjson/PIN`.

### The reviewer agent

`lode review check` and `lode review serve` run the independent reviewer agent
of WL-1839, in `internal/reviewer`. Two agents look at a change: the
first reports faults, the second gives each fault the chance that the project
would repair it later. When the chance that at least one of them is repaired is
0.85 or more, the change is stopped, and every finding of 0.25 or more must be
settled. Both agents get file-reading tools
only, over a copy of the repository as of the change, with no history.

`--model` and `--weigher` name the models of the first and the second agent. By
default another vendor's model reads, because Claude writes most of the code, and
Claude weighs. A Claude model runs through Claude Code, which must be installed and signed in. The
models listed in `apiModels` (`internal/reviewer/api.go`) are asked over OpenAI's
API instead, with the key in `OPENAI_API_KEY`. That table also holds their
prices, which only feed `cost_usd` and `--monthly-limit`: correct them when the
vendor changes them, and add a model there with a benchmark result.

`codex:` before an OpenAI model of that table, as in `--model codex:gpt-6.2-sol`,
runs it through Codex, which must be installed and signed in
(`codex login`, `codex login --device-auth` without a browser, or
`CODEX_ACCESS_TOKEN` with a ChatGPT Business or Enterprise workspace). Its use
then counts against the ChatGPT plan, and `cost_usd` says what it would have cost
over the API. Codex runs in an empty directory without its shell, web search or
configuration. It reads the change through the hidden `--tree-tools <directory>`
of `lode review serve`, which only serves the same file tools over MCP. A used-up
plan fails the review with Codex's own message.

`lode review check [--base <ref>] [--head <ref>] [--json]` reviews a local range
and prints the verdict. It needs no server and posts nothing. `--json` prints
`{"verdict", "summary", "findings": [{"file", "line", "deleted", "title",
"detail", "failure", "severity", "confidence", "weight", "why", "stops"}],
"risk", "needs_person", "resolved", "model", "cost_usd", "seconds"}`.

`lode review serve [--once] [--jobs <n>] [--monthly-limit <usd>]` answers the
change reviews that wait for the signed-in actor, which must be the project's
`review_agent`. It fetches each pull request with this machine's git
credentials and submits one round with `client = agent`: the heads it read, a
thread for each finding, its own earlier threads that are now settled, and the
reasons a person must approve too. When the change moved meanwhile, it reads
the change again. A review that fails posts nothing and is tried again after a
wait that grows to 30 minutes. A verdict the server refuses is sent again
without a new review, as long as the commits are the same. `--monthly-limit` stops it from starting reviews
once the month's have cost that much. The sum is in `spent.json` in the cache
directory. `deploy/reviewer/` runs it next to the server.

## Editing a body in the SPA

The SPA edits a body at two routes (WL-REQ-1868): `/projects/$projectId/$kind/$n/edit`
for documents and tasks, and `/projects/$projectId/rule/$n/edit` for rules.
Opening one takes the body's lock (`/api/v1/locks/{kind}/{id}`); a save sends
`if_body_sha256` and `lock_session`. An agent or `lode` edit sends neither, is
never refused for a lock, and turns the open editor's next save into a 409
conflict that carries the new text. `e2e/bodylocks_test.go` drives this path.

## Authoring guidance starts from rules

Every surface that teaches design authoring (root `CLAUDE.md`, the
`lode:writing-docs` skill, the `lode:worklode` skill and its
`references/specs-and-docs.md`) says the same thing (WL-REQ-1300): find
the affected rules with `lode search` or `lode rule list`, change them with
`lode rule add`, `edit`, `link` and `supersede`, change a spec only to change
its arrangement, and name rule refs in a plan's `covers`. A new surface that
teaches authoring says it too.

## When the CLI changes

Adding, renaming or removing a command; changing a flag; changing a `--json`
shape; changing a config key, env var, or hook name — any of these:

1. **Run the drift test.** `go test -trimpath ./internal/cmd -run TestAgentSurfaces`
   names every stale invocation and the file and line it sits on. It runs under
   `make test`, so CI catches it on any PR that touches Go.
2. **Fix the in-tree surfaces it names.** Prose is not enough: the surrounding
   explanation usually rots with the invocation.
3. **Regenerate the command catalog** if a command or a flag changed:
   `go test ./internal/cmd -run TestCommandReference -update-command-ref` (also
   under `make test`, so a forgotten regen fails CI on its own).
4. **Regenerate the Codex mirror** if any manifest text changed:
   `./scripts/sync-codex-marketplace.py`.
5. **Update the downstream surface.** If the change touches onboarding —
   `lode login`, `lode project`, `lode install`, `.worklode/config.toml`, the
   lifecycle hooks — update `worklode-onboarding` in
   `~/git/sunstone/claude-plugins` and bump its `lode-cli-version:` stamp. The
   drift test prints this reminder on failure because it cannot check it.
6. **Ask the staleness question** below.

### What the drift test does not cover

It resolves command paths and long flags against the cobra tree, and checks
`--kind` values against the set that command's usage string names — tied to
`ns.TaskKinds` by a test, so the check cannot follow a usage string that has
itself drifted. `--kind` alone gets the value treatment because it is the flag
agent docs get wrong: a task kind is not a document kind, and `spec` is a
retired task-kind spelling the server still accepts as a deprecated alias, but
agent docs must not use it.

The two claim surfaces — `lode work next` and `lode task claim --next` — take
a comma-separated list of kinds (WL-REQ-171), and their usage names only the six
a ranked pick can hand out, since a decision and a rally are never in the ready
set. The drift test splits a list value and checks each element, so
`--kind design,spike,review` in a skill is checked the same way a single kind
is.

It says nothing about whether the surrounding explanation is still true, whether
a `--json` field an agent parses still exists, or what a command now does
differently. It also does not read the design corpus, which lives in the
backbone rather than this tree (055), for the reason below.

### Specs and plans are not corrected for a rename

A rename leaves old spellings behind in the corpus. **They stay.** A spec states
what was decided; an executed plan records what someone did. Rewriting either to use
today's spelling makes it describe a decision that was not taken or an execution
that did not happen, and the git history that would have shown the substitution
is one more diff to read past. WL-REQ-306 states the same rule from the other
end: command names appearing incidentally in a spec are illustration, not
specification.

What a rename does owe the corpus is a **pointer**, and only where a section's
subject *is* the command surface — a table of spellings, a "command surface"
heading. That is an ordinary amendment (see the `lode:writing-docs`
skill): the inline `> **Amended by spec NNN.**` note next to the heading, and
a `lode rule link <renaming rule> --amends <renamed rule>` edge. A section that
merely mentions a command in passing gets nothing.

The current surface is `lode --help`, the generated command catalog, and
WL-REQ-306. No spec is a substitute for any of the three.

Rule refs follow the same rule. A rule is a `requirement` or `catalogue` (a
plan builds it), an `invariant` (it binds every task in its project), a
`definition` (one term), a `principle` (a stance other rules refine) or a
`userstory` (what a persona can do, and why), and its ref prints with its kind's
infix: `WL-REQ-<n>` for a requirement or catalogue, `WL-US-<n>` for a user
story, `WL-RULE-<n>` otherwise (WL-REQ-1642). Agent-facing examples
show `WL-REQ-<n>` where the rule is a requirement. Stored text keeps
`WL-RULE-<n>`, which resolves by number. The kinds are
explained in the `lode:writing-docs` skill.

An invocation that is deliberately unresolvable — documenting a command before
it ships — goes in `internal/cmd/testdata/agent-surface-exempt.txt` with a
comment saying why and when it comes out.

## Skill lifecycle

Two populations, with different blast radius. `.claude/skills/` is internal to
this repo; `plugins/claude/lode/skills/` ships to every `lode` user.

### Rule or skill

Guidance whose subject is a set of files is a rule in `.claude/rules/`: a
`paths:` glob loads it whenever an agent touches a matching file, so it does
not depend on a `description` matching the prompt. Guidance that spans files,
or that has no path to key on, stays a skill. A rule's cost is that it loads
in full on any match, so keep it to what an agent editing those files has to
know. A rule needs no `CLAUDE.md` bullet of its own; the section's list of
rule filenames is the index.

### Adding a skill

Add one when a topic has recurring triggers *and* a body that would otherwise
bloat `CLAUDE.md`. One skill per subsystem. The `description` decides whether
the skill ever fires, so spell out the concrete phrases and paths that should
trigger it, and name the neighbouring skill it is not. A new
`.claude/skills/` entry also gets a bullet in `CLAUDE.md`'s "Where the rest of
the guidance lives" in the same commit.

### Retiring a skill

- **`.claude/skills/`** — delete it. Git history is the tombstone. Remove its
  `CLAUDE.md` bullet in the same commit, or the pointer outlives the file.
- **`plugins/claude/lode/skills/`** — a skill with `disable-model-invocation:
  true` is a `/lode:*` slash command that users have in their fingers. Leave it
  one release as a stub naming its replacement, then delete it. Model-invocable
  skills carry no muscle memory and can go straight away.

### The staleness question

Step 6 of the checklist: *does any skill now exist only to explain something the
CLI no longer does?* A skill whose trigger phrases all name removed surface is
dead weight that still competes for the model's attention. Retire it rather than
patching around it.
