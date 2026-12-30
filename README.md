# worklode

## What it is

worklode is Sunstone Institute's org-wide work tracker: one authoritative
view of planned and in-progress work across all repos, replacing a
hand-maintained `TASKS.md` + GitHub issue sync. It ships as a single Go
binary, `lode`, backed by a PostgreSQL database, with an append-only event log
giving full provenance for every state change. Work arrives from two
sources — a GitHub App (issues, PRs, reviews, CI, releases) and a Flux
notification-controller webhook (deployments) — and is read back through the
`lode` CLI or the web app. The design lives in the backbone itself: `docs/specs.md`
maps it, and `lode show WL-SPEC-75` is the execution backbone the
rest builds on.

## Quickstart

Start the stack with Docker Compose — it brings up Postgres, runs the
migrations, then starts the server. The server reads its database connection
from `LODE_DSN` (a `postgres://...` DSN; the `--dsn` flag overrides it), which
the compose file already sets. `LODE_BOOTSTRAP_TOKEN` creates the initial
admin actor the first time the database is empty. It must match
`^wl_[0-9a-f]{40}$` — the exact form `wl_$(openssl rand -hex 20)` mints.
A bare `openssl rand -hex 20` (no `wl_` prefix) fails validation at startup:

```bash
export LODE_BOOTSTRAP_TOKEN=wl_$(openssl rand -hex 20)
docker compose up -d
```

`LODE_DOC_DEPTH_LIMIT` (or `--doc-depth-limit`) sets how deep an anchored
document section may go and still be addressable (WL-RULE-201). It defaults
to 3, and a value below 1 fails the boot. Raising it is always safe; lowering
it is refused for any document whose already-accepted anchors it would orphan.

`LODE_GLOSSARY_PROJECT` (or `--glossary-project`) names the project whose
glossary spec (slug `glossary`) is the instance glossary (WL-REQ-1368). A
term a project does not define resolves there. Unset, the instance has no
glossary.

`LODE_INTAKE_PROJECT` names the project where sharing an idea creates its
intake task (WL-REQ-1799). An id that names no project fails the boot.
Unset, ideas can be filed but sharing one is refused.

Install the end-user binaries: the `lode` CLI, `lode-hook` and
`lode-statusline`, which agent harnesses invoke on every lifecycle event, and
`lode-eventbus`, the local event bus that shares one event stream among a
machine's clients.

```bash
make install    # builds all four with -trimpath into /usr/local/bin or ~/bin
```

Or via a package manager:

- macOS (Homebrew): `brew install sunstoneinstitute/tap/worklode`

Point the CLI at it, either via `~/.config/worklode/config.toml`:

```toml
server = "http://localhost:8080"
token = "wl_..."   # the LODE_BOOTSTRAP_TOKEN value
```

or via environment variables:

```bash
export LODE_SERVER=http://localhost:8080
export LODE_TOKEN=$LODE_BOOTSTRAP_TOKEN
```

Then create a project, map a repo to it, add a task, and claim it:

```bash
lode project add sunstone-web --name "Sunstone Web"
lode project repo add sunstone-web sunstoneinstitute/sunstone-web
lode project crew add sunstone-web ada --role editor --lead
lode task add --project sunstone-web --title "Fix the footer link"
lode task claim <task-id>
```

A project's Crew is who is working on it and what they do there: `lode
project crew add <project> <actor>` adds one role-labelled member. The role
is one of a fixed set and defaults to `member`; one actor may hold several,
and `--lead` names the one accountable human (a project has at most one).
`lode project crew add <project> --invite <name>` names somebody who cannot
sign in yet; `lode project crew link` puts them on the Crew once they can.
`lode project crew remove <project> <actor>` takes a member off again,
dropping every role they hold at once — a member who still owns open work on
the project is refused with each item named, and the lead cannot be removed
before the lead is handed off. `lode project crew transfer` asks for that
handoff, and both leads accept it on the project's Crew page in the web app.

Managing projects, actors, and tokens requires an admin actor; the
bootstrap actor is admin, and `lode actor add --admin` creates more.

### Blob storage (optional)

Task bodies can embed images and carry attachments once an
S3-compatible bucket is configured:

```bash
export LODE_BLOB_ENDPOINT=https://hel1.your-objectstorage.com
export LODE_BLOB_BUCKET=sunstone-worklode-blobs
export LODE_BLOB_REGION=hel1
export LODE_BLOB_ACCESS_KEY=...
export LODE_BLOB_SECRET_KEY=...
```

`LODE_BLOB_SPOOL_DIR` is where uploads are spooled while being
hashed; it defaults to the system temp directory. It must be
writable — the server refuses to start if blob storage is
configured and it is not, since otherwise every upload fails at
runtime. Containers running with a read-only root filesystem need
a writable volume mounted there; `deploy/base/deployment.yaml`
mounts one and sizes it.

The bucket must stay private: presigned URLs are the only anonymous
read path, and they expire after five minutes.

With none of this set, `POST /api/v1/blobs` returns `501` and
everything else behaves exactly as before.

### Project scoping

Commands that act on a set of tasks — `lode task list`, `lode task add`,
`lode task claim --next`, `lode work next`, `lode board` — scope
themselves to the project of the repo you are in. The project is resolved in
this order, first hit wins:

1. `--project <id>` or `--repo <owner/name>` on the command line.
   `--project=` (explicitly empty) means *all projects*.
2. `current_project` in the repo's `.worklode/config.toml` (or `.lode/`),
   found by walking up from the working directory.
3. `current_project` in `~/.config/worklode/config.toml`.
4. The repo's `origin` git remote, resolved against the repo → project
   mappings created by `lode project repo add`.
5. Nothing — the command runs across every project.

Step 4 needs no setup beyond the mapping already on the server, so a fresh
clone or a new worktree is scoped correctly on the first command. Its answer
is cached in `~/.cache/worklode/remotes.json` for a week (an unmapped repo for
an hour), so it costs one request per repo, not one per command. Anything that
goes wrong there — no remote, an unreachable server, an unmapped repo — falls
through to step 5 rather than failing the command.

To see what the current directory resolves to:

```bash
lode project resolve
# worklode (WL) — from git remote git@github.com:sunstoneinstitute/worklode.git (cached)

lode project resolve --refresh   # re-query the server
```

To pin a project explicitly, set it in `.worklode/config.toml` at the repo
root:

```toml
current_project = "sunstone-web"
project_key = "WL"   # design-doc shorthand key for this repo, e.g. WL-SPEC-77
```

```bash
lode task add --title "Fix the footer link"   # goes to sunstone-web
lode task list --project=                     # opt back out to all projects
lode board --repo sunstoneinstitute/other     # name a project by its repo
```

Inside a scoped repo, commands that take a task id also take a bare task
number: `lode task show 12` means `WL-12`. Full ids work everywhere.

The CLI merges the repo config over `~/.config/worklode/config.toml`. It may
set `server` and `current_project`, but not `token` — repo configs tend to be
committed, and the token belongs in the OS keychain (or `LODE_TOKEN`).

The web app is at http://localhost:8080/.

## Network exposure

The compose file publishes port 8080 on loopback only
(`"127.0.0.1:8080:8080"`). Keep it that way on shared hosts: the web board
is unauthenticated *because* the compose file sets `LODE_WEB_OPEN=1`, and
`/metrics` is unauthenticated by construction (bearer tokens cover `/api/v1`
only), so anyone who can reach the port can read every task. Compose sets the
flag for you — following the quickstart verbatim needs no extra step, and no
export to add.

A server with neither `LODE_WEB_OPEN` nor `LODE_OIDC_*` refuses to serve any
web page at all: `503`, naming the missing configuration. That is the default
outside compose, and it is deliberate — accidental openness is the hazard, so
serving anonymously is an explicit choice.

To serve other machines, configure `LODE_OIDC_ISSUER` and
`LODE_OIDC_CLIENT_ID` and drop `LODE_WEB_OPEN` rather than only widening the
mapping to `"8080:8080"`; then put a TLS-terminating reverse proxy or
firewall in front.

## GitHub App setup

Create a GitHub App on the `sunstoneinstitute` org and install it org-wide
(all repos). Configure:

- **Webhook URL**: `https://<host>/hooks/github`
- **Webhook secret**: a random string, set as `LODE_GITHUB_WEBHOOK_SECRET` on
  the server
- **Subscribe to events**: Issues, Pull requests, Pull request reviews,
  Workflow runs, Releases, Pushes, Deployment statuses, Merge groups
- **Repository permissions**: Contents: read (pushes, releases), Deployments:
  read (deployment statuses), Actions: read (environment discovery), Commit
  statuses: write (the deploy order status, `docs/github-advanced-setup.md`). Without
  Actions: read, repos stay at `done_state = merged` and tasks stop advancing
  there. The change review gate needs more, listed in
  `docs/github-advanced-setup.md`.
- **App credentials**: set `LODE_GITHUB_APP_ID` and
  `LODE_GITHUB_APP_PRIVATE_KEY` (the PEM) on the server so it can mint
  installation tokens for repo discovery.

For local testing without a public URL, forward deliveries from a real repo:

```bash
gh webhook forward --repo=sunstoneinstitute/<repo> \
  --events=issues,pull_request,pull_request_review,workflow_run,check_run,check_suite,release,push,deployment_status \
  --url=http://localhost:8080/hooks/github
```

or use a [smee.io](https://smee.io) relay as the App's webhook URL and pipe
it to the same local endpoint.

## Setup checks & reconciliation

Two commands answer "is this wired up, and did anything get missed" (WL-REQ-294):

- `lode doctor` — client-side setup checks: config, token, server
  reachability, `current_project`, git hooks, worktree lease. It exits
  non-zero on any failure and names the fix for each, and still reports what
  it can with the server unreachable.
- `lode task reconcile [--repo X | --task Y] [--since D] [--dry-run]` — repair
  what ingestion missed, admin only. Engine 1 replays stored `*.ignored`
  events; engine 2 polls GitHub for missed PR, merge and release facts. Each
  reports its own section, so one being skipped or failing does not hide what
  the other did: `--task` skips the replay, and the poll is skipped when the
  server has no GitHub App configured.

```bash
lode task reconcile --repo acme/app --dry-run  # what would be repaired
lode task reconcile --since 720h               # org-wide, last 30 days
```

`--since` takes RFC 3339 or a Go duration against the server clock. Read
`lode task reconcile --help` before scheduling it: `--since` means a different
column per engine, and the poll's `repaired` list reports what the run
*observed*, not what it changed — both are easy to build a wrong alert on.

## Flux setup

Point Flux's notification-controller at `/hooks/flux` with a
`generic-hmac` Provider and an Alert watching your Kustomizations/HelmReleases:

```yaml
apiVersion: notification.toolkit.fluxcd.io/v1beta3
kind: Provider
metadata:
  name: worklode
  namespace: flux-system
spec:
  type: generic-hmac
  address: https://<host>/hooks/flux
  secretRef:
    name: worklode-hmac
---
apiVersion: v1
kind: Secret
metadata:
  name: worklode-hmac
  namespace: flux-system
stringData:
  hmac-key: <same value as LODE_FLUX_WEBHOOK_SECRET>
---
apiVersion: notification.toolkit.fluxcd.io/v1beta3
kind: Alert
metadata:
  name: worklode
  namespace: flux-system
spec:
  providerRef:
    name: worklode
  eventSeverity: info
  eventSources:
    - kind: Kustomization
      name: "*"
    - kind: HelmRelease
      name: "*"
```

Set `LODE_FLUX_WEBHOOK_SECRET` on the server to the same HMAC key, and
`LODE_CLUSTER_ENV_MAP` to map cluster names to environments, e.g.
`LODE_CLUSTER_ENV_MAP="hzprod=prod,hzdev=dev"`. Only `dev` and `prod` are
valid environments — any other value is a startup error, since delivery
tracking has no other stage. A cluster missing from the map falls back to
`dev`.

## Data catalog setup

`POST /hooks/catalog` receives what a data catalog reports about an artifact
and files it as evidence against whatever open deliverable, task or document
declared that artifact address (WL-RULE-121). Authentication is the same
`generic-hmac` scheme as the Flux hook: `X-Signature: sha256=<hex>` over the
exact request bytes, keyed by `LODE_CATALOG_WEBHOOK_SECRET`. An unset secret
answers 503. `X-Catalog-Delivery` is the idempotency key when the emitter has
one; without it the SHA-256 of the body is used.

```json
{
  "event": "dataset.published",
  "artifact": "bigquery://sunstone-prod/cow/casualties",
  "state": "published",
  "catalog": "prod",
  "version": "2026-08-19T09:12:00Z",
  "url": "https://catalog.example.org/datasets/cow.casualties",
  "occurred_at": "2026-08-19T09:12:03Z",
  "detail": {}
}
```

`artifact` and `state` are required; `state` is one of `published`, `updated`,
`deprecated`, `removed`, `failed`. The ack is
`{"status":"ok"|"duplicate"|"unrouted"}` — `unrouted` means the delivery was
recorded but no open entity declares that address. Artifact addresses are
compared exactly (whitespace-trimmed, no case or scheme normalisation).

## CMS setup

`POST /hooks/cms` is the same ingest contract as `/hooks/catalog`, for
`sunstone-cms`'s publish transitions: `X-Signature` over the exact request
bytes, keyed by `LODE_CMS_WEBHOOK_SECRET`, `X-CMS-Delivery` as the
idempotency key. The payload additionally requires `published_by` and
`approved_by` — who hit publish and who approved, both non-blank after
trimming. A delivery missing either is a 400 before any event is recorded
(WL-REQ-124): the publish fact without the person would rebuild the
invisible-sign-off problem the whole spec exists to remove. Both fields are
merged into the filed evidence's `detail` alongside anything the CMS itself
sent there.

**The contract is provisional.** No data-platform emitter exists yet; it is
shaped after the Flux hook and will be settled against the first real one.

## Task branches

Task branches are rendered from `LODE_BRANCH_TEMPLATE` on the server (default
`{{ .id }}-{{ .slug }}`, e.g. `WL-7-fix-the-thing`). The server is the
authority: `lode work next` and `lode task claim` use the branch the claim response
returns. Worktrees live under `worktree_dir` (default `.worktrees`),
configurable per repo in `.worklode/config.toml`. `LODE_WORKTREE_DIR` overrides
`worktree_dir` on the client, but it is for one-off and CI use only: it does
not persist anywhere, so a later session started without it will not
recognise worktrees created with it set. Set `worktree_dir` in the repo config
instead for anything durable.

## Plan token budget

A plan document's body is bounded by a token budget the server enforces
(12 S19): past `LODE_PLAN_TOKENS_SOFT` (default `32000`) `lode doc add` and
`lode doc edit` print a warning; past `LODE_PLAN_TOKENS_HARD` (default
`64000`) the write is refused. A project may override either bound with
`lode project set settings <id> plan_tokens_soft=<n> plan_tokens_hard=<n>`.
Only plan bodies are measured; specs and ADRs are unaffected.

## Change review gate

A project can hold its pull requests until they are reviewed (WL-REQ-1777):

```bash
lode project set settings <id> review_agent=<actor> review_gate=advisory
```

- `review_agent` is the agent actor whose approval counts. Without one, only a
  person decides.
- `review_gate` is `off` (the default), `advisory` or `enforce`. Unless it is
  `off`, Worklode opens a review for every open pull request of the project's repos and
  posts the commit status `worklode/review`. Under `advisory` the status is
  always `success`, and its description says what the gate found. Under `enforce`
  it is `success` only while the change is approved, and Worklode then lands the
  pull request.

An approval counts for the exact commits and base branches it was given for. A
change to a migration, sign-in code, deploy files or the gate itself needs a
person too. So does a change after a person asked for changes: a push does not end
that, and neither does closing the pull request and opening it again. A person
decides on the web page or with a `lode login` token.
`docs/github-advanced-setup.md` covers the App permissions and how to make the
status required, which `enforce` relies on.

## Task secrets

Tasks can declare the credentials their executor needs, by symbolic name,
without ever storing a value in worklode (WL-REQ-67).

- **Declaring:** `lode task add --secrets KUBECONFIG_HZDEV,OPENALEX_API_KEY …`
  or `lode task edit <id> --secrets …` (`--secrets none` clears). Names come
  from `lode secret catalog`; a declared name missing from the catalog is a
  claim-time warning, never a failure.
- **The ceremony:** `lode work next`/`lode work resume` take one consent for the
  task's non-baseline names, then one `op run` authorization that resolves
  every reference under a single 1Password sign-in. Values go straight into
  the OS keystore (service `worklode:<task-id>`); `.worklode/secrets.env`
  holds `op://` references only, never values. Declining is recorded and
  credentialed steps then block; having no operator to ask (an agent-driven or
  `--json` `lode work next`) records nothing and defers the ceremony to a later
  `lode work resume` run in a terminal.
- **Running:** `lode secret exec -- <command>` injects exactly the task's
  materialized names into the child's environment; `lode secret status`
  shows declared vs. materialized state. Items are purged on `lode work submit`,
  `lode work block`, and worktree removal — merely leaving a worktree keeps them,
  since the lease is still yours; `lode secret purge --task <id>` is the
  manual escape hatch.
- **Server side:** the catalog is a `LODE_SECRETS_CATALOG_PATH` file, projected
  from the `worklode-secrets-catalog` 1Password item into a per-environment
  `worklode-secrets-catalog` Secret by an ExternalSecret. It's deliberately
  not in this repo (WL-REQ-69); entries are added in 1Password, not
  by PR — `deploy/secrets-catalog.example.toml` shows the shape.
  Both deployments currently run without a catalog, so the feature is off
  there and `lode secret status` says so. Turning it back on means restoring
  the overlay ExternalSecret, the base volume and `LODE_SECRETS_CATALOG_PATH`
  that WL-1534 removed.
- **Guarantees:** worklode stores names only — values never touch disk, logs,
  or the event log; the `secrets_materialized` event records names, not
  values.

Two constraints worth knowing: the keystore is the platform's own — Keychain
on macOS, Secret Service on Linux — so a headless Linux box with no Secret
Service running cannot materialize secrets and falls back to the
block-on-missing-secret path instead. And macOS and Windows cap a keystore
item at roughly 2.5-3 KB (Secret Service does not), so a catalog
entry must model a credential, not a whole credentialed asset — a full
kubeconfig doesn't fit everywhere and has to be split into a plaintext template
plus the client credential that actually needs protecting.

## SSO (optional)

Human login via the org Keycloak is off unless both `LODE_OIDC_ISSUER` and
`LODE_OIDC_CLIENT_ID` are set; unset behaves as before (tokens minted only by an
admin or the bootstrap token). When enabled:

| Var | Meaning |
|---|---|
| `LODE_OIDC_ISSUER` | e.g. `https://auth.sunstoneinstitute.ai/realms/sunstone` |
| `LODE_OIDC_CLIENT_ID` | e.g. `worklode` |
| `LODE_PUBLIC_URL` | external base URL, for the web login callback |
| `LODE_MCP_PUBLIC_URL` | optional second base URL for MCP clients, may carry a path prefix (needs OIDC) |
| `LODE_SESSION_SECRET` | HMAC key for web session cookies (required when OIDC is enabled) |

Users then run `lode login` to obtain a 30-day `wl_` token from their SSO
identity. Agent/service tokens are unchanged.

`lode login` opens a browser and completes over a loopback port. Where it
cannot — no opener installed, or no display, as over SSH — it prints a URL to
open on any machine and waits for the one-time code that page shows you to be
pasted back. `--no-browser` asks for that directly.

The web session cookie is `Secure`, so web login requires the server to be
reached over HTTPS (or `localhost`); the `lode login` CLI flow is unaffected.

## Knowledge graph projection

When `LODE_GRAPHSERVER_URL` is set, `lode-server` mirrors every project's
tasks into the data-platform knowledge graph (WL-REQ-251). A background
projector follows the `state_log` outbox and, for each dirtied project,
replaces its named graph (`https://worklode.io/ns/graph/project/<id>`)
wholesale on graph-server's `main` branch — checkpointed in the
`graph_projection` table so a crash or restart resumes rather than re-scans
everything.

| Var | Meaning |
|---|---|
| `LODE_GRAPHSERVER_URL` | base URL, e.g. `https://graph.dev.sunstoneinstitute.ai` (required to enable projection; must be an absolute http(s) URL) |
| `LODE_GRAPHSERVER_TOKEN_URL` | Keycloak token endpoint (client-credentials) |
| `LODE_GRAPHSERVER_CLIENT_ID` | OAuth2 client id, e.g. `dataplatform-svc` |
| `LODE_GRAPHSERVER_CLIENT_SECRET` | OAuth2 client secret |

The three Keycloak variables must be set together or not at all; with none of
them set, the client runs unauthenticated, which only works against a
graph-server started without `AUTH_ENFORCE`. Unset `LODE_GRAPHSERVER_URL`
disables projection entirely; set but otherwise misconfigured, it fails
`lode-server`'s boot rather than silently running without it.

Forcing a full re-projection — after a schema change to the projected shape,
say — is a watermark rewind: `UPDATE graph_projection SET last_txid = 0`. The
next run treats every project as dirty again.

The watermark counts *transactions*, not `state_log` rows, and the scan stops
at the commit horizon (`pg_snapshot_xmin`) for the reason WL-REQ-106 gives for
the event log: `state_log` ids are assigned at INSERT time, so a slower
transaction can commit a lower id after a faster one committed a higher one,
and a row-id watermark would skip it. The cost is the same as the event log's
— a long-running transaction anywhere on the instance holds the horizon, and
so the projector, back; `worklode_event_horizon_id` is where that shows.

**When one project is stuck.** The watermark is global, but a failure is not:
a project that cannot be rendered or written is recorded in
`graph_projection_failures` and the watermark advances past it, so the rest
keep flowing. `worklode_graph_projection_quarantined_projects` staying above
zero is the signal — `worklode_graph_projection_runs_total{result="error"}`
climbing without it means the batch itself is broken, not one project. Which
project, since when, and the last error is what `lode graph quarantines`
prints (`GET /api/v1/graph/projection/failures`), since the metric is
deliberately unlabelled — WL-REQ-32 keeps the project set, which is not closed,
out of a label. The projector re-attempts a quarantined project immediately,
then on a 1m→30m doubling backoff, and immediately again whenever the project
has new task activity. The row is
deleted the moment a projection succeeds; deleting it by hand only forgets
that the project owes one.

The compose stack ships **no** graph-server; the Oxigraph container it can
start is test-only (see `docs/follow-ups.md`), so projection has nowhere to
write locally today.

## Drift & overview

The graph holds two layers of the same `dct:requires` relation: **declared**
(what a design document says the architecture is, one named graph per doc) and
**observed** (what the code, the manifests and the estate actually do, one
named graph per deriver source). Drift is the set difference between them —
edges observed but not declared are violations, edges declared but not observed
are stale intent (WL-SPEC-79).

Each deriver owns exactly one graph and replaces it wholesale, so a run is
idempotent and re-running is free: the runner hashes the rendered N-Triples,
stores the hash in the graph, and short-circuits when it matches. A run that
produced no triples will not replace a graph that currently holds content —
that is nearly always broken inputs, not an empty world — unless you say
`--allow-empty`.

Derivers split by what they read. The repo-local ones (`go-imports`,
`repo-layout`) need a checkout, so each repo runs them from its own CI:

```bash
lode graph derive                 # writes observed/<source>/<host>/<owner>/<repo>
lode graph derive --dry-run       # print the N-Triples instead of writing
```

The server-side ones (`pr-affects`, `deploy`) read the backbone's own rows and
run in one place, admin-only:

```bash
lode graph derive --server        # POST /api/v1/derive
```

Reading the result — every command takes `--json`, which passes the server's
own bytes through, or re-encodes the same shape when `--component`/`--task`
narrowed it client-side:

| Command | Shows |
|---|---|
| `lode graph drift [--component IRI] [--acknowledged]` | violations and stale intent; accepted deviations, marked expired |
| `lode graph gaps` | components with no governing document, and repo paths no component claims |
| `lode task critical-path [--task ID]` | the estimate-free critical path, plus any dependency cycles |

`GET /drift` renders the same views as a read-only web page. All of it needs
`LODE_GRAPHSERVER_URL` (see the table above) — without it the critical
path still works, since it comes from the backbone, and the
graph-backed reads answer 503.

## Backups

Backups are owned by CNPG (CloudNativePG) in-cluster; the compose stack has
no backup mechanism of its own.

## Org skills

`lode skill` manages the org-wide agent skill registry, synced from git
source repos named in `LODE_SKILL_SOURCES` (comma-separated
`owner/repo@ref:glob` entries, e.g.
`sunstoneinstitute/claude-plugins@main:plugins/*/skills/*`; requires the
GitHub App):

- `lode skill sync` — trigger a full server-side re-sync (admin).
- `lode skill list` — list skills known to the server.
- `lode skill recommend` — cosine-similarity matches for a task or free text.
- `lode skill install <name>[@<hash>]` — fetch a skill into the local
  content-addressed store (`~/.worklode/store`), linked by name from
  `~/.worklode/skills`. Add `--link <harness>|all` to publish it into that
  harness's own skills directory.

Pin skills to a task with `lode task add --skill <name>` (repeatable) or
after the fact with `lode task set skills <name...> <id>` (no names clears
them); `lode task skills <id>` shows what is pinned, and pinned skills are
always inlined in `lode task brief`.

Recommendations and `lode search` share one retrieval path over the corpus
index (WL-REQ-254). Its dense arm needs `LODE_EMBEDDING_URL`, `LODE_EMBEDDING_MODEL`
and `LODE_EMBEDDING_CONTEXT_TOKENS` (the model's context window, which sizes
the chunks) on the server, and, if the endpoint requires auth,
`LODE_EMBEDDING_API_KEY`; the default deployment points the URL at a CPU
embeddings service in the same namespace rather than a third-party API. An
asymmetric model wants a different instruction on a query than on a stored
document, so it also reads `LODE_EMBEDDING_QUERY_PREFIX` and
`LODE_EMBEDDING_DOCUMENT_PREFIX` (both empty for a symmetric model).
`LODE_INDEX_INTERVAL` sets
how often the background loop indexes new documents, tasks and skills
(default `5m`).

With `LODE_EMBEDDING_URL` unset, both still work on the lexical arm alone:
search answers `provider: "none"` with real results, and recommendations fall
back to pins plus lexical matches.

## Worklode plugin (Claude Code)

Installing the `lode` CLI is covered in Quickstart above; this section covers
the agent-facing pickup workflow built on top of it.

Run `lode install` inside a repo to install both integrations at once: three
git hooks and the Claude Code hook bindings described below. It is idempotent —
safe to re-run.

| git hook | What it does |
|---|---|
| `pre-commit` | Heartbeat: renews the current task's lease on every commit. |
| `post-merge` | Reports a merge that lands on the default branch here, so the task advances without waiting for a GitHub webhook. |
| `post-commit` | The same reporter, for the squash merges and conflict-resolving commits `post-merge` never sees. |

Each chains whatever hook was already installed on the same event; `pre-commit`
additionally chains the `pre-commit` framework when the repo has a
`.pre-commit-config.yaml`.

```bash
lode install                     # git hooks + Claude Code bindings
lode install --no-agent          # git hooks only
lode install --no-vcs            # Claude Code bindings only
```

The merge reporters are a NOP unless HEAD is the repo's default branch, which
is never true inside a worktree — so an ordinary commit on a task branch costs
one local `git` call and no network.

`--vcs` defaults to `git` and `--agent` to `claude-code`; those are the only
supported values today, and the flags exist so another VCS or agent can be added
without changing the CLI shape.

### Agent session tracking

`lode-hook` reports which coding-agent session is working a task, so the
backbone can show what is running right now. Sessions are recorded against the
task's lease; a lease outlives many sessions (restarts, `/clear`, resuming the
next day), and one session can span several leases as it moves between
worktrees.

The reporting agent comes from `LODE_AGENT`, defaulting to `claude-code`.
Accepted values: `claude-code`, `codex`, `copilot`, `cursor`, `aider`,
`opencode`, `pi`, `amp`, `other`. Anything else is recorded as `other`, with a warning naming
the unrecognised value — a hook never fails its triggering event, so rejecting
the id outright would just lose the session.

`lode-hook --list` prints every supported event, what `lode install` binds it
to, and what its handler does.

Claude Code bindings:

| `lode-hook` event | Claude Code event |
|---|---|
| `session-start` | `SessionStart` |
| `heartbeat` | `Stop`, `StopFailure`, `SubagentStop`, `Notification` |
| `worktree-enter` | `PostToolUse` matcher `EnterWorktree` |
| `session-end` | `SessionEnd` |

`worktree-create` and `worktree-remove` are not bound to Claude Code.
`WorktreeCreate`/`WorktreeRemove` are delegation hooks: binding one makes it
*the* worktree creator, replacing Claude Code's built-in `git worktree add`, and
`EnterWorktree` then fails unless the hook prints the path it created. Both
events stay available for scripts that do create Worklode's own worktrees
(under `.worktrees/` by default); invoke them as `lode-hook worktree-create` /
`lode-hook worktree-remove`.

Install these bindings into a repo with:

```
lode install                           # .claude/settings.local.json
lode install --scope project           # .claude/settings.json
```

`lode uninstall` (same flags) removes both integrations again: it restores
whatever git hooks Worklode preserved and strips every managed `lode-hook`
binding (including legacy `lode hook` bindings written before the binary
split) from the settings file. Both
commands are idempotent, the VCS side never touches a hook it does not
recognize as its own, and the agent side only touches those managed command
forms, so third-party hooks on the same events are left alone.

`.claude/settings.local.json` is gitignored, so a linked worktree's own
checkout never receives it via git the way it would a committed file. `lode
work next` mirrors it anyway when the local scope is already installed at
the
repo root: it writes the same bindings (and status line, if that's ours too)
into the new worktree, so a developer who ran `lode install` once keeps
Claude Code integration in every worktree. A repo where local scope was never
installed is left alone — `lode work next` mirrors an existing choice, it never
makes one.

Heartbeats are debounced to one per minute per worktree, so binding `Stop` is
cheap even in a fast conversation. Every hook stays inside the 2s backbone
timeout and never fails the event that triggered it.

`worktree-exit` has no Claude Code binding: `ExitWorktree` reports no path, and
by the time the hook fires the session's directory has already been restored to
the one being returned to — so acting on it would close the wrong session. It
requires an explicit path in `tool_input` and is a NOP without one. A session
that leaves a worktree ages out instead: its `last_seen_at` stops advancing, and
the row is closed for good when the lease is released, expires, or the task
completes.

### Task activity log

A task page's Activity card shows how its agent sessions went: prompts,
finished subagents, skills, compactions, rejected tool calls, permission mode
changes and exhausted API retries. Worklode stores none of it. It reads the
events from ClickHouse on request, and takes one for a task when its session
id is registered on one of the task's leases and its time falls inside that
lease.

| Setting | Meaning |
|---|---|
| `LODE_CLICKHOUSE_DSN` | ClickHouse account, `http[s]://user:password@host[:port][/database]`, database `worklode` by default; empty omits the card |

#### The `worklode` database in ClickHouse

Agents export everything they do to ClickHouse's `otel` database, prompts and
user identities included. Worklode's account cannot read that.
`deploy/clickhouse/worklode.sql` creates a `worklode` database with three small
tables, and materialized views that copy the columns Worklode needs into them
as records arrive:

| Table | Holds |
|---|---|
| `token_points` | token counts: time, session id, service, repository, model, effort, speed, source |
| `requests` | tokens and speed per request to the model |
| `activity` | the Activity card's events, with only the attributes it shows |

An administrator applies the file, then creates the account with `readonly = 1`
and one grant, `SELECT ON worklode.*`. The file's header has the command that
copies records from before the views existed. Rows expire after 30 days, as they
do in `otel`.

### Token cost

Token usage comes from the agents' own OpenTelemetry export, which the platform
stores in ClickHouse. The server reads it every five minutes with
`LODE_CLICKHOUSE_DSN`, from the `worklode` database described above. Its rows
come from the `claude_code.token.usage` counter for Claude Code, and from the
completed-response log records for Codex. Without a DSN nothing is read and no
usage is recorded.

`lode-hook` sends no usage. It registers which session holds which lease, and
that is how a token finds its task: a record bills to the task whose lease the
session held at the record's time. Usage outside any lease is project overhead,
billed to the project its repository is mapped to. Usage from an unmapped
repository is not stored; `worklode_usage_window_tokens` counts it.

Each read replaces whole UTC days, today and the two before it, so reading the
same records twice does not double-count. After an outage it reaches back to the
last read that succeeded, 29 days at most, because ClickHouse keeps 30. Older
days stay as they were recorded.

A prompt is not one number. It bills as four separate classes, at rates that
span a factor of twenty:

| Class | Rate vs. base input | What it is |
|---|---|---|
| `input_tokens` | 1x | the uncached remainder of the prompt — **not** the prompt size |
| `cache_creation` 5m TTL | 1.25x | prefix written to cache |
| `cache_creation` 1h TTL | 2x | same, at the longer TTL |
| `cache_read_input_tokens` | 0.1x | prefix served from cache |

Output is billed separately and is never cached; last turn's output re-enters
the next prompt and is billed as a cache read from then on.

The classes are not interchangeable. On one real session of this repo — 1.9k
uncached input, 354k cache writes, 11.8M cache reads, 58k output — the correct
figure is **$10.88**. Pricing every input token at the base rate gives $62.12;
using only `input_tokens` and `output_tokens` gives $1.45.

Usage is recorded per model, because one session mixes them (a main loop on
one, subagents on another) at several-fold different rates. It is also recorded
per reasoning effort, and `lode task cost` lists both.

Rates live in `model_prices` and are effective-dated, so a past session keeps
pricing at the rate that applied when it ran. Correcting a rate or filing one
ahead of its date is a row, not a redeploy. A model with no rate on file is
reported as unpriced rather than billed at zero.

```
lode project show                 # current project, last 30 days
lode project show --project wl --days 7
lode project show --days 0        # all history
```

The Claude Code plugin (`lode` plugin, `plugins/claude/lode/` in the
`sunstoneinstitute/claude-plugins` repo, installable from the Sunstone
plugins marketplace) provides a `/lode:*` slash-command flow for agents
picking up work:

- `/lode:next` — claim the next ready task, create its `.worktrees/<id>-<slug>`
  git worktree, bind the lease to it, and start from the injected task brief.
- `/lode:resume` — re-acquire the task already bound to the current worktree.
- `/lode:done` — submit the task for review, release the lease, and print a
  worktree-cleanup hint.
- `/lode:block --on <id>` — record a real blocker on another task and
  release the lease.
- `/lode:status` — read-only report of the current task, lease, and
  heartbeat state.
- `/lode:setup-merge-queue [owner/repo]` — one-time repo setup (auto-merge,
  `merge_group` checks, merge queue) so `/lode:done` can hand a PR to the
  queue; see `docs/github-advanced-setup.md`.
- `/lode:consolidate-specs [scope]` — merge a project's overlapping specs into
  one current-state spec per subsystem, with owner review and a final check
  before the sources are retired.

These are thin wrappers over the underlying `lode` subcommands: `lode work
next`, `lode work resume`, `lode work submit`, `lode work block`,
`lode work status`, and `lode task brief <id>`.

## Development

Requires Go 1.25. Run the test suite with:

```bash
go test ./...
```

Store tests need a reachable Postgres (default
`postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable`,
override with `TEST_POSTGRES_DSN`); each test creates and drops its own
ephemeral database. Tests skip when Postgres is unreachable, unless `CI` is
set.

### Server on the host

To iterate on `lode-server` without rebuilding the image, run only Postgres
in compose and the server on the host:

```bash
make dev-db      # compose Postgres on :5432, migrated from the host
make dev-server  # bin/lode-server on :8080 with LODE_WEB_OPEN=1
make dev-web     # Vite on :5173 with hot reload, proxying to :8080
```

`make dev-up` runs all three: `dev-db`, then `dev-server` and `dev-web` side
by side in one terminal. Ctrl-C stops both. `make dev-down` removes the
compose containers and keeps the database volume.

Stop compose's `worklode` service first if it is running
(`docker compose stop worklode`): it holds port 8080. Set
`LODE_BOOTSTRAP_TOKEN` before the first `make dev-server` on a fresh
database. If port 5432 is taken, set `LODE_POSTGRES_PORT` (for example
`export LODE_POSTGRES_PORT=5433`) for both compose and the make targets;
`DEV_DSN` overrides the whole database URL.

For the dense arm of search, run `make dev-embeddings` before
`make dev-server`. It needs `docker login ghcr.io`. `make dev-server`
uses it when it answers on `LODE_EMBEDDINGS_PORT` (default 8081).
`make dev-up EMBEDDINGS=1` starts it too and waits for it before starting the
server.

Open http://localhost:5173. Vite serves the SPA's routes from source and
proxies every other path (the API and the login) to the server.

Migrations live under `deploy/base/migrations/` and use
[golang-migrate](https://github.com/golang-migrate/migrate). They are no
longer embedded in the binary or applied automatically — `lode-server` expects
the schema to already exist. Apply them explicitly with
`lode-migrate --dsn <postgres-dsn> --migrations-path deploy/base/migrations`
(the `docker-compose.yml` `migrate` service does this before `worklode`
starts; in Kubernetes an initContainer does the same from a ConfigMap).
Never edit a migration that has already shipped — add a new pair instead:

```
NNNN_name.up.sql
NNNN_name.down.sql
```

where `NNNN` is the next sequence number.

### Graph-server acceptance (WL-REQ-252)

`e2e/graphserver_test.go` proves the knowledge-graph hand-off end-to-end
against a live data-platform graph-server: Keycloak client-credentials
auth, a named-graph PUT to the fixed `main` branch, a GSP read-back, and a
drift query over `/sparql`. It skips unless configured:

```bash
export LODE_GRAPHSERVER_URL=https://graph.dev.sunstoneinstitute.ai
export LODE_GRAPHSERVER_TOKEN_URL=https://auth.sunstoneinstitute.ai/realms/sunstone/protocol/openid-connect/token
export LODE_GRAPHSERVER_CLIENT_ID=dataplatform-svc
export LODE_GRAPHSERVER_CLIENT_SECRET="$(op item get dataplatform-svc --fields credential --reveal)"
go test -tags e2e ./e2e/ -run TestGraphServerAcceptance -v
```

Each run writes one uniquely-named graph and deletes it afterwards, so runs
never collide; point `LODE_GRAPHSERVER_URL` at prod to re-certify after a
graph-server deploy, at the cost of two extra commits in prod's Nessie history
per run (the write and the cleanup delete, both on `main`). The three
`LODE_GRAPHSERVER_*` credential variables must be set together or not at all;
with none of them set, the client runs unauthenticated, which only works
against a graph-server started without `AUTH_ENFORCE`. The client behind it
lives in `internal/graphserver`; the manual equivalent is the data-platform
runbook `docs/runbooks/2026-07-22-worklode-projector-acceptance.md`.

### CI gate (who may run PR checks)

`pr-checks.yml` opens with a cheap `triage` job; the lint/test/build/kustomize
jobs `needs: triage` and run only when `triage.outputs.run == 'true'`. A PR runs
the checks when its author is the repo owner, an org member, or an invited
collaborator (GitHub's `author_association`), or when a maintainer has applied
the `can-be-tested` label. Applying labels needs Triage+ on the repo, so an
outside contributor cannot self-authorise; the workflow listens for the
`labeled` PR event so adding the label re-triggers the run.

The gate also skips the checks for **docs-only PRs** — every changed file
markdown (`*.md`) or under `docs/` or `www/`. The `can-be-tested` label
overrides this. Jobs skipped via `if:` count as satisfied for
branch-protection required checks, so a skipped run does not block merging.

Some markdown is input rather than prose, and is **exempt** from that skip
because changing it can break something no other job would catch:

| Exempt path | What would go unchecked |
|---|---|
| `plugins/` | the Codex marketplace mirror check |
| `CLAUDE.md`, `internal/cmd/CLAUDE.md`, `.claude/skills/`, `docs/agent-surfaces.md` | `TestAgentSurfaces`, which catches agent instructions naming `lode` commands or flags that no longer exist |

The skip is a CI-correctness gate, not a review one. Nothing CI runs reads
prose for injected instructions, so exempting a path here does not make its
content trustworthy — that is what review at merge is for.

## License

MIT — see [LICENSE](LICENSE).
