---
name: worklode-ci
description: Use when changing CI workflows or asking why a check did or did not run — "CI skipped my PR", "docs-only PR", "can-be-tested label", "lint/test did not run", "add a CI check", "the workflow", "paths filter", "www/ deploy", "e2e suite", "spec-gate failed", "Spec: trailer". Covers the docs-only skip and its plugins and agent-surface exemptions, the code-scope gate on the Go jobs, and the spec gate.
---

# CI, workflows, and repo layout

## The docs-only skip

Docs-only PRs (only `*.md`, `docs/`, `www/`) skip CI checks; the
`can-be-tested` label forces a run.

Some markdown is input, not prose, and is **exempt** from that skip — a PR
touching only these still runs CI:

- `plugins/` — shipped content behind the Codex mirror check
- `CLAUDE.md`, `internal/cmd/CLAUDE.md`, `.claude/skills/`,
  `docs/agent-surfaces.md` — the agent surfaces `TestAgentSurfaces` checks for
  stale `lode` invocations

The skip is a correctness gate, not a review one: nothing CI runs reads prose
for injected instructions, so do not add paths to the exemption on that basis.

## The code-scope gate

The Go jobs (lint, test, build-image) run only when a PR touches something
that can change their result, decided by the `triage` job's `code` output rather
than a `paths:` filter, because a reusable workflow cannot take one. The
patterns are `CODE_INERT` and `CODE_ANYWAY` in `pr-checks.yml`, tested by
`scripts/ci-code-scope_test.sh`.

`can-be-tested` does **not** force it — that label authorises CI, it does not
make untouched Go worth rebuilding.

## The plugins job

The `plugins` job runs when a PR changes anything under `plugins/claude/`
(the `triage` job's `plugins` output). It runs `claude plugin validate` on
every folder there and `claude plugin test` on each one with `*.test.ts` or
`*.test.tsx` files, so a new plugin needs no workflow edit. Warnings do not
fail it. It runs on the `gha-agent-host` label, which asserts `claude` is
installed, and only for trusted PRs. When the runner cannot find `claude`,
fix the `gh-runner` role in the `host-setup` repo, never the workflow.

## The spec gate

The `spec-gate` job runs `lode gate check` on every admitted pull request
(WL-REQ-8). When a path in the `[gate]` table of `.worklode/config.toml`
changes, the PR body or a commit message needs one trailer naming a rule:
`Spec: WL-REQ-<n>` (optionally `amended`, or a reason word such as `fix`), or
`Spec: none <reason>` (WL-REQ-7). A section value such as
`Spec: WL-SPEC-72 sec-4` fails; run `lode show WL-SPEC-72#sec-4` to read the
rule ref there. The job makes no Worklode API call, so CI names that command
rather than the ref.

The `commit-msg` hook runs the same check locally (WL-REQ-1549), so a commit
that stages a `[gate]` path is refused without the trailer. The trailer may be
in the message or in any commit since the merge base with the remote default
branch. Merge, cherry-pick and revert commits are skipped; `--no-verify` skips
the hook, and CI still checks.

The job also fails an added line that cites a spec section by number
instead of by rule ref (WL-REQ-1791). In Go only comments are checked.
Fenced code blocks, inline code spans and double-quoted text are skipped, so
put a section marker you mention rather than cite in backticks. When a line
still names an anchor without citing a section, such as an HTML fragment in
code, put `spec-gate:ignore` at the end of the line, or on its own comment
line to cover the next line.

## `www/`

`www/` is the static marketing site: own deploy workflow, shares no code with
the Go build.

## `e2e/`

`e2e/` drives the stack through public surfaces only (HTTP API, signed
webhooks, web pages) — never direct store writes. Keep it that way; it exists
to prove the real user path works. Run it with `make test-e2e` (build tag
required, `TEST_POSTGRES_DSN` reachable).

`e2e/browser_test.go` drives the built web app in a real browser. It skips in
the `test` job, which has no web build, and runs in the `webapp` job right after
`pnpm build`, inside a pinned Playwright image that brings Chromium. There
`LODE_E2E_BROWSER` turns a missing browser or build into a failure, so CI never
skips it. Run it locally with `make test-browser`.
