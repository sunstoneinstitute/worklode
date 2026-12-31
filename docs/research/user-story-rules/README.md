# User story rules: handoff

A snapshot, taken on 2026-12-31, of the user story work in the Worklode
backbone, so that a session without access to the backbone can read it. It is a
copy: change the rules in the backbone, never here.

- [rules.md](rules.md): the rules, in full
- [tasks.md](tasks.md): the tasks, in full

## State

| Ref | Subject | State |
|---|---|---|
| WL-REQ-1642 v6 | Rule kinds: `userstory` replaces `capability`, refs print as `WL-US-<n>` | accepted |
| WL-REQ-1654 v3 | `US` is a ref type | accepted |
| WL-REQ-1975 v1 | User story fields: persona, goal, outcome, beneficiaries | draft |
| WL-REQ-1976 v1 | Project personas, a project setting with proposals | draft |
| WL-REQ-1844 v2 | Progress by user story | draft; the accepted v1 says "capability" |
| WL-REQ-1845 v1 | Search by user story | draft |
| WL-REQ-1832 v2 | MCP kind aliases, with "user story" | draft |
| WL-1191, WL-1193 | The `capability` kind and its coverage | deployed to prod |
| WL-1888 | Rename the kind to `userstory` | ready, not on `main` |
| WL-1889 | Progress page by user story | ready, not on `main` |
| WL-1192 | Coverage and search by user story | ready |

WL-REQ-1814 and WL-REQ-1367 are in `rules.md` as context for the user story's
lead sentence. WL-1458 is in `tasks.md` because it links rules to their parents.

## Missing from this branch

**Unmerged code.** WL-1888 says that user story work is under way elsewhere and
names `internal/store/progressstories.go`. On 2026-12-31 that file was on no
branch pushed to `origin`. Find it before starting WL-1888 or WL-1889.

## Where `main` still says `capability`

- `internal/designdoc/resolve.go`, `internal/model/rule.go`
- `internal/store/covers.go` (`CapabilityCovered`)
- `internal/refkind/refkind.go`: `US` is a reserved project key, but no
  registered ref type, so `WL-US-<n>` does not resolve
- `deploy/base/migrations/0111_capability-rule-kind.up.sql` (the check constraint)
- `ns/concept.ttl`, `ns/ontology.ttl`, `ns/task-kinds.ttl`, and the generated
  `internal/ns/gen.go`
- the `worklode` and `writing-docs` skills under `plugins/claude/lode/skills/`
