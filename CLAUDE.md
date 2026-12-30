# CLAUDE.md

> Before starting work, read `.worklode/agent-instructions.md` in the repository root if it exists.

Worklode project: worklode

**No `lode` binary.** When `command -v lode` fails and the Worklode MCP server
is connected, pass the same arguments to the server's `lode` tool (WL-REQ-1862)
and use the GitHub MCP tools in place of `gh`. Replace the `work` commands with
the session-key lease (WL-REQ-265): claim with `task claim <id> --worktree
mcp:<session id>`, renew with `task renew <id>`, finish with `task submit <id>`
or `task block <id> --by <id>`, then `task release <id>`. `task start` takes no
lease.

Apply the `lode:writing-style` skill's plain-language style whenever writing
specs, plans, docs, or other prose in this repo.

## What this is

Worklode is Sunstone's org-wide work tracker and coordination layer for
multi-agent, multi-repo work. It builds eight Go executables from one module
(WL-REQ-15): `lode` (CLI), `lode-hook` and `lode-statusline` (short-lived agent
hot paths), `lode-eventbus` (the local event bus, WL-REQ-1922), `lode-server`,
`lode-watch`, `lode-migrate` (operator side), and `lode-gate-check` (CI's spec
gate, never shipped), backed by Postgres with an append-only event log for
provenance. The old
subcommand shims (hook, statusline, serve, watch, migrate) were removed
after the first split release shipped (WL-REQ-18, WL-319).

**Design documents live in the backbone, not in this tree (WL-SPEC-77).**
Specs and plans are rows in Postgres, read and written through `lode
doc`. `docs/specs.md` is the map of the fifteen specs; `lode show WL-SPEC-75`
starts you on the execution backbone. `lode search <query>` ranks documents,
tasks and skills together when you know what you are looking for but not where
it is (WL-REQ-261).
A spec arranges rules of six kinds (requirement, catalogue, invariant,
definition, principle, userstory) linked by `refines`, `specDependsOn` and `references`; a rule is
sized to be applied with its context closure alone (`lode show <rule> --closure`,
WL-REQ-1367).

**To read what a spec says, use `lode show <ref> --inline`.** That folds every
in-force amendment and supersession into the text, attributed to the section it
came from. A bare `lode show WL-SPEC-75` gives you what the spec said when it was
written, without the amendments folded in. For a targeted read, use the
native selector (`lode show WL-SPEC-80 --inline --section sec-8`) rather than
filtering rendered output with `sed`; use `lode doc show <ref> --json` for
structured section and edge metadata.

**Design work changes rules, not spec text** (WL-REQ-1300). Find the
affected rules with `lode search` or `lode rule list --doc <spec>`, then change
them with `lode rule add`, `lode rule edit`, `lode rule link` and `lode rule
supersede`. Touch a spec only to change its arrangement (`lode rule arrange`,
`lode rule unarrange`). A plan's `covers` names rule refs. `lode doc add` and
`lode doc edit` still create plans and specs; the `lode:writing-docs` skill
covers both.
**Never add a gap to `docs/follow-ups.md`.** It is the frozen v1 backlog: read
it to avoid filing a duplicate, but file a new gap as a Worklode task marked as
a follow-up (`lode task add --follow-up-to <task>`), or fix it in the task you
are on. The `filing-follow-ups` skill says which.

## Where the rest of the guidance lives

Root `AGENTS.md` symlinks to this file. Repo skills are shared through
`.agents/skills`, which symlinks to `.claude/skills`. Refer to a skill with
"Use the `<plugin>:<skill>` skill"; keep slash syntax for actual Claude Code
commands.

Claude Code loads path-scoped rules from `.claude/rules/`. Codex uses nested
`AGENTS.md` files carrying the same instructions. Before working in a subtree,
read its applicable nested `AGENTS.md` files, including when starting from the
repo root. The scopes are `deploy/base` (migrations), `internal/store` (write
errors), `internal/cmd` (CLI conventions), and `web/app` (the web app).
`www/AGENTS.md` covers site copy.

When editing `AGENTS.md`, `CLAUDE.md`, or `.claude/rules/**`, read
`.claude/rules/instruction-sync.md` and update every corresponding surface
in the same change. Preserve symlinks and the original path conditions.

When changing a closed set of values (task kinds or states, rule kinds,
edges, doc statuses, document header keys, ...) or a skill that lists one, read
`.claude/rules/skill-enumerations.md`.

A **skill** is invoked by name or by its `description` matching the work,
and carries a procedure that spans files or has no single path. The skills:

- **Writing or editing a spec or plan through `lode doc`** —
  document metadata and edges, `covers`, `{#sec-N}` anchors, amend/supersede, the `ns/`
  `wl:` ontology and its camelCase term naming, and the spec/plan/task model
  (what is a claimable task vs a document status). See
  the `lode:writing-docs` skill.
- **Touching `plugins/claude/lode/` or its marketplace mirrors** — the
  `/lode:*` slash commands, the `lode-worker` agent, the marketplace, and the
  generated Codex mirror. See
  the `worklode-lode-plugin` skill.
- **Changing CI, workflows, or `www/`** — the docs-only skip, the
  `can-be-tested` label, the code-scope gate on the Go jobs. See
  the `worklode-ci` skill. Editing the site's own copy is a separate
  concern from its CI: see "`www/` copy style" below for the language
  rules, and `www/CLAUDE.md` for the accuracy bar its content is held to.
- **Changing the CLI in `internal/cmd`** — every skill above, both plugin
  marketplaces, and the org onboarding skill in another repo hardcode `lode`
  invocations. `docs/agent-surfaces.md` is the register of those surfaces and
  the checklist for keeping them true; it also holds the rules for adding and
  retiring a skill. Naming a new or renamed command follows the nine rules in
  `internal/cmd/CLAUDE.md`'s "Naming" section (`WL-SPEC-81`).

## Commands

Prefer the `Makefile` targets over bare `go build`/`go test` — they build and
test with `-trimpath`, matching what CI and the release Dockerfiles do, so a
local pass means the same thing a CI pass does. `-trimpath` also strips the
absolute source path from the build id, so every worktree under `.worktrees/`
shares one build cache instead of recompiling the world per worktree:

```bash
make build      # go build -trimpath -o bin/lode ./cmd/lode
make build-user # the four end-user binaries: lode, lode-hook, lode-statusline, lode-eventbus
make build-all  # all eight executables
make bin/lode-server   # one executable, by name: bin/<any of the eight>
make install    # build and install the four end-user binaries to /usr/local/bin
make test       # go test -trimpath -race -count=1 ./...
make test-e2e   # e2e suite (build tag required, TEST_POSTGRES_DSN reachable)
make test-browser # build the web app and drive it in a real Chrome against the server
make test-scripts # the tests scripts/ keeps for its own tooling; CI's lint job runs this
make vet        # go vet ./...
```

`lode-hook` and `lode-statusline` run on every agent lifecycle event, so their
transitive imports are a guarded boundary: no Cobra, Goldmark, `internal/api`,
`internal/store`, Prometheus, or Kubernetes. `lode-eventbus` is held to the
same boundary.
`internal/disttest/deps_test.go` fails the build when one creeps back.

For anything a Makefile target doesn't cover — a single test, one package —
fall back to `go build`/`go test` directly and add `-trimpath` yourself — **never
run either bare** — for both reasons above:

```bash
go test -trimpath ./internal/store -run TestClaim   # single test
./scripts/check-migrations.sh --no-fix    # migration-number collision check
lode doc lint <file>                 # lint a draft's anchors before posting it
lode doc lint                        # report the corpus's dangling references
./scripts/nsgen.py                  # regenerate internal/ns/gen.go from ns/concept.ttl
```

Store tests need a reachable Postgres with **pgvector**
(CI uses `pgvector/pgvector:pg17`); default DSN
`postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable`,
override with `TEST_POSTGRES_DSN`. Each test creates and drops its own
database. Tests skip silently when Postgres is unreachable unless `CI` is set
— a green local run without Postgres proves less than it looks like. The
ClickHouse readers' tests skip the same way without a server on
`http://default:test@localhost:8123` (or `TEST_CLICKHOUSE_DSN`):

```bash
docker run -d -p 127.0.0.1:8123:8123 -e CLICKHOUSE_PASSWORD=test -e CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1 clickhouse/clickhouse-server:26.9
```

Local stack: `export LODE_BOOTSTRAP_TOKEN=wl_$(openssl rand -hex 20)` then
`docker compose up -d` (Postgres + migrations + server; web UI on
`localhost:8080`). Compose also reads `.env` (gitignored) from the repo root.
`cp .env.example .env` and uncomment what you need. A `.env` value may be an
`op://` reference: `make up` (and the `dev-*` targets) run under `op run` when
`.env` holds one, plain `docker compose` does not. `.env.example` documents
every `LODE_*` variable in `docker-compose.yml` and `deploy/base/`. Adding or
removing a server variable in either place updates `.env.example` in the same
change.

## Architecture

Request flow: `internal/cmd` (cobra commands, both server and client sides) →
`internal/cli` (HTTP client, project scoping, rendering) → `internal/api`
(HTTP server: the `/api/v1` API, the session-gated web app, `/metrics`, OIDC
login) → `internal/store` (all Postgres access via pgx; domain logic like task
state machine, ranking, atomic `claim` live here). Every web page is the React
app in `web/app`, which reads and writes through `/api/v1`. Only the login code,
consent and error pages are HTML from Go templates
(`internal/api/loginpages.go`).

**`internal/cmd` decides, `internal/cli` renders.** The seam is "does it know
what cobra is", and it holds in both directions. `internal/cli` never imports
cobra — that is what lets `internal/hookrun` and `internal/worktree` reuse it.
Going the other way: every human-readable view of an `internal/model` shape —
list *or* detail — is a `cli.*Table`/`cli.*Render` function in
`internal/cli/render.go` taking an `io.Writer`, and a cobra `RunE` fetches,
picks `--json` or human, and calls exactly one of them. So nothing under
`internal/cmd` builds a `tabwriter` or formats a timestamp itself; a one-line
confirmation that needs a time uses `cli.LocalTime`, and cell formatters
(`cli.Money`, `cli.HumanTokens`, `cli.DocNumber`, `cli.KeySuffix`) are shared,
never re-derived. What legitimately renders in `internal/cmd` is output over
values that never cross the API: `lode doc import`'s dry run over walked corpus
files, `lode-hook`'s list of hook names, `lode work next`'s no-work guidance.
`internal/cmd/renderrule_test.go` catches the two tells a view has drifted back
— a hand-built tabwriter, a hand-formatted timestamp — but it is a tripwire,
not the rule; this paragraph is.

**One model, not one per package (WL-RULE-1349).** Every shape that crosses the
HTTP boundary — entities, response projections, request bodies — is declared
once in `internal/model` (stdlib imports only). `internal/store` scans into
it, `internal/api` serializes it, `internal/cli` decodes it, and the web app's
types are generated from it. Field names are wire names (`Project`, not
`ProjectID`). Only two kinds of type stay package-local: `internal/store` scan
plumbing, and `internal/api` transport internals (`Subject`, sessions, route
guards). Anything else needs an amendment to WL-RULE-1349, not a new struct.
`internal/model/modelrule_test.go` enforces this and names what it rejects;
`deps_test.go` keeps the package a stdlib-only leaf. Read the failure message
before working around either.

Every route is guarded through one table. `internal/api/router.go`'s
`routeGuards` names the permission each route requires — or `open("why")` when
it deliberately needs no worklode identity — and `NewServer` refuses to boot on
a route the table does not name or a table entry no route uses, so a new
endpoint cannot ship unguarded. `internal/api/authz.go` holds the policy: a
per-request `Subject`, a `grants` table of permission → roles, and a
default-deny `Decide`. There is no RBAC model yet — the two roles are the
`user`/`admin` Keycloak already syncs (WL-REQ-49) — so add real roles by editing
that table, never by adding a check inside a handler. A write on the session
cookie goes through one more gate on top of that table's permission check:
`internal/api/sessionwrite.go`'s `sessionWriteAllowed` (WL-REQ-1770), which
enforces same-origin, the web app's `X-Requested-With` header and a JSON body.
The actor is the session's, never one the request names (WL-REQ-1338). A web
page may name in `X-Lode-Actor` whom it was loaded for (`pageActorSignedIn`, same
file). A read or write that names somebody else than the session's actor is then
refused with a 401. The header is optional, and never says who acts.
Every `/api/v1` row also has a `routeDoc` (request body, success and
distinct-error responses, query parameters) in the `internal/api` file
that serves the route, one `<stem>RouteDocs` map per file, merged into
`routeDocs` in
`internal/api/openapi.go`, which reflects the `internal/model` types into
the OpenAPI 3.1 document served at `GET /api/v1/openapi.json`.
`registerRoutes` refuses to boot on a route without a descriptor or a
descriptor without a route; `make openapi` writes the document to
`bin/openapi.json`. A route's query parameters are one `internal/model`
`*Params` struct with `query` tags, decoded by `readQuery` in
`internal/api` and encoded by `withParams` in `internal/cli`, so the two
sides share one declaration and `queryrule_test.go` fails a handler that
reads the query string any other way.

**The web app.** `lode-server` serves the React SPA on `LODE_PUBLIC_URL`, the
host the API is on (WL-REQ-1303). `registerSPA` registers each `spaRoutes` path
to the SPA shell and its build output at `/static/`. `registerAddresses`
registers the canonical addresses, which serve the shell, redirect or answer
404 (WL-RULE-1306), and the ones the web interface once had, which
`oldaddresses_test.go` lists. One login session covers the pages and the API
(WL-REQ-1308). The SPA's source is `web/app/` (read its `AGENTS.md`). `make
web` builds it into `internal/webapp/dist`, which the binary embeds, and
`make web-clean` puts the committed placeholder back.
`web/app/src/routes.json` lists the SPA's paths: `spa_routes_test.go`
fails when `spaRoutes` disagrees with it, and
`router.test.tsx` fails when the router does (WL-REQ-1305). A `/api/v1`
request without a bearer token acts as the session's actor, or the open
subject on a `LODE_WEB_OPEN` instance; its writes must also send
`Sec-Fetch-Site: same-origin`, `X-Requested-With: lode-web` and a JSON
content type (WL-REQ-1307, WL-REQ-1770). The SPA also sends `X-Lode-Actor`
with every request but three: `whoami`, the release of a body lock, and the live
streams, since an `EventSource` sends no headers. The SPA's types come from the
OpenAPI document: `make web-gen` regenerates
`web/app/src/api/schema.d.ts`, which is never edited by hand, and CI fails
when it drifts (`scripts/check-openapi-client.sh`, WL-REQ-1309). The MSW
mocks are typed from it, so a mock shaped unlike the Go type fails
`pnpm typecheck`. `e2e/webapp_test.go` drives the pages and the API over HTTP,
and `e2e/browser_test.go` drives the built app in a real browser.

**One MCP endpoint.** `internal/mcp` serves `/mcp` (WL-REQ-1822) on the same
host. Its tools call the API mux in-process with the caller's own token, so
authorization stays in `routeGuards` and never forks into the tools
(WL-RULE-1823). A project-scoped tool takes a handle from `project_use`, never
a bare project name. `e2e/mcp_test.go` drives it over HTTP.

Ingest paths write through the same store layer: `internal/hooks` (GitHub App
webhooks — including `merge_group` and `repository_ruleset` for the merge
queue — and Flux webhooks, both HMAC-signed).

Cross-cutting pieces: `internal/gitexec` (every `git` subprocess in the
binary, so environment policy and error shape live in one place — a guard
test fails the build on a direct `exec.Command("git", ...)` anywhere else),
the files `lode install` manages — git hooks in `internal/githooks`, agent
settings in `internal/harness` — neither of which `internal/cmd` reimplements,
worktree-bound leases (`internal/worktree`,
`internal/hookrun`), agent-session tracking — the hooks own session lifecycle
only; `internal/usage` reads token usage from ClickHouse on a background loop
and replaces each session's stored usage by UTC day (WL-REQ-279), and
`store/pricing` prices it from effective-dated rows in `model_prices`, never
hardcoded rates.
Also the org skill registry with pgvector
embeddings (`internal/skillsync`, `skillstore`), the corpus index over
documents, tasks and skills (`internal/corpusindex` chunks a subject on its
own section anchors, `internal/indexer` is the background convergence loop
that keeps `index_chunks` agreeing with the corpus, and `store.Search` runs
both retrieval arms — dense over pgvector, lexical over a `simple` tsvector —
fused by reciprocal rank behind `GET /api/v1/search` and `lode search`,
WL-REQ-259), and `internal/eventbus`
(offset-tracked subscribers over the events log, read via `lode event tail
--follow` and by the project Progress page's live stream, WL-REQ-1339).
Its one subscriber, `doc-lifecycle`, mints the review and planning
tasks a document's lifecycle calls for (WL-REQ-109) — triggered by
submitting a document (`lode doc submit`) or accepting a spec, and minting
the task is not doing the review or the planning it asks for (WL-REQ-170): the
rules are a pure function in `internal/watcher`, the executor that feeds them
is `internal/api/docwatch.go`, and `NewServer` starts the loop only when the
caller passes a `BackgroundCtx`. The project Progress page (WL-SPEC-85) says how
much of each spec exists and what moves it next: `internal/progress` is the
pure derivation — plan state, section state, spec grouping, next act — from
one `store.ProjectProgress` read, recomputed per request and never stored, and
`internal/api/progress.go`, `web/app/src/pages/ProjectProgress.tsx` and `lode
doc progress` are the three readers of it.

The backbone (this repo, Postgres) owns execution facts and design-document
artifacts; derived architecture facts and the queryable view of both belong to
the data-platform knowledge graph (WL-SPEC-79), which receives documents by
projection. No fact has two owners — keep new state on the right side of that
split.

## Conventions

- Tokens are `wl_` + 40 hex chars everywhere (bootstrap, minted, e2e
  fixtures); anything else is treated as a token hash, not a plaintext.
- Task branches are rendered from `LODE_BRANCH_TEMPLATE` (default
  `{{ .id }}-{{ .slug }}`, e.g. `WL-7-fix-the-thing`); the server is the
  authority on branch names. Worktrees live under `worktree_dir` (default
  `.worktrees`), configurable per repo in `.worklode/config.toml`.
  `LODE_WORKTREE_DIR` overrides it client-side for one-off/CI use, but it
  doesn't persist, so `worktree_dir` is the durable setting. A worktree's task
  id is read via `worktree.Layout.TaskID` (`internal/worktree`), which needs
  `extensions.worktreeConfig` in the repo's own local config — `lode install`
  and `lode work next` both set it.
- **Integrating a diverged `main` is a rebase, never a merge.** When local
  `main` is ahead and `origin/main` has also moved, `git pull --rebase` before
  pushing; a merge commit created only to absorb remote commits is noise in the
  trunk. Rebasing rewrites the SHA of every replayed commit, so check first
  whether an open PR's head sits on one of them (`gh pr list --state open`) —
  that PR goes stale with an empty diff instead of landing. Say so and let the
  author decide; never quietly substitute a merge.
- **`main` has a merge queue, so a PR is queued, not merged.** `gh pr merge
  <n>` enqueues it and the queue lands it after its own `merge_group` run;
  `--delete-branch` is refused outright, and a `--squash`/`--merge` flag is
  ignored with a warning, because the ruleset sets the strategy. So merging a
  PR whose checks already passed is `gh pr merge <n>`, then poll `gh pr view
  <n> --json state` until it stops being `OPEN` — an enqueue is not a landing,
  and "already queued to merge" on a second attempt means the first one worked.
  The worker's `gh pr merge --auto --squash` straight after `gh pr create` is a
  different move and stays right: it arms the queue before checks pass.
  `docs/github-advanced-setup.md` covers the ruleset and `merge_group` wiring.
- `MODEL_SELECTION.md` defines which Claude Code or Codex model tier and
  reasoning effort each agent role uses when working this repo with subagents.
- `e2e/` drives the stack through public surfaces only (HTTP API, signed
  webhooks, web pages) — never direct store writes. Keep it that way.
- **A file is named after the feature it serves, not the mechanism it uses.**
  A feature that spans layers carries the same stem in every package —
  `model/doc.go`, `store/docs.go`, `api/docs.go`, `cli/docs.go`,
  `cmd/doc.go` — so `ls internal/*/doc*.go` is the whole vertical, and
  reading one feature never means opening a file that is mostly other
  features. Plurality follows what the layer already uses (singular in
  `model/` and `cmd/`, plural in `store/` and `api/`); don't rename working
  files to normalize it. A mechanism-named file (`client.go`, `render.go`,
  `server.go`) holds only what every feature in that package uses:
  transport, config, the shared cell formatters. In `internal/cli` a feature
  file carries both halves of that feature — its `Client` methods and its
  `*Table`/`*Render` functions — because the thing an agent opens is the
  feature, and the client/render seam that matters is the one against
  `internal/cmd`, described above. 2000 lines is the ceiling: past it an
  agent's read of the file gets chunked, and a file that long has stopped
  being one feature. `filerule_test.go` fails the build on the ceiling and
  names the files still over it. The ceiling is the part a test can check;
  the naming is the part review has to hold.

## `www/` copy style

Copy in `www/` (the marketing site) follows stricter rules than the rest of
this repo's prose, which stays free to use em dashes and contrastive framing
the way this file already does. `www/index.html` copy must:

- **State what Worklode does and is, never what it isn't or replaced.**
  No antithesis: don't write "X, not Y", "X rather than Y", or "X instead
  of Y" to define a feature by contrast. ("Skills delivered on demand,"
  not "Skills delivered, not registered.") A contrast is fine only when it
  carries information the reader needs to tell two real cases apart, not
  as a rhetorical device.
- **No em dashes.** Use a period, comma, or colon instead. (Box-drawing
  section dividers in HTML comments, `<!-- ── Hero ── -->`, aren't visible
  copy and are exempt.)
- Prefer short, direct sentences; cut filler that only pads a sentence to
  sound more confident.

Before landing a copy change, check the diff for `—`, `rather than`, and
`instead of`, and fix any hit that isn't load-bearing. See `www/CLAUDE.md`
for the accuracy bar that copy is also held to.

## Metrics

Server-side changes that add an HTTP endpoint, background loop, outbound
call, or store operation with meaningful outcomes must add or extend
`worklode_*` Prometheus metrics in the owning package, with tests. Follow the
conventions in `WL-REQ-32` (Prometheus metrics): nil-safe metrics
struct in the owning package's `metrics.go`, `prometheus.Registerer`
threaded from `serve.go`, bounded label values, `worklode_` prefix.

## Learned

- **Dependent increments are stacked PRs; land a stack through the top PR.** When an increment depends on an earlier unmerged change, open it as a stacked PR (base = the earlier branch), never one PR carrying the whole stack against `main`. To land: squash each PR to a single commit on top of its base (n squashes, n−1 rebases, force-push), let CI go green on every head, then submit the stack to the merge queue through the top PR — GitHub's stack API groups them (stack #690, 2026-09-22) and the queue lands one commit per PR on `main` (#686, #688, #689). Do not retarget the top PR to `main` and close the lower ones.
- **Clause versions: a draft is rewritten in place; accepted versions are locked.** Editors autosave after debouncing, so a write to a clause whose newest version is `draft` rewrites that version — the version number does not move and no row is added. Once the arranging document is accepted the version is locked; a later text change inserts the next version and marks the clause draft again until its document is accepted. Never mint a clause/doc version per save; check the newest version's status before writing (increments #686/#688/#689, commit f590417e).
