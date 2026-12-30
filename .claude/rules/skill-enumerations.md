---
paths:
  - "ns/**"
  - "deploy/base/migrations/**"
  - "internal/model/**"
  - "internal/refkind/**"
  - "internal/designdoc/**"
  - "internal/store/rules.go"
  - "internal/store/ruleedges.go"
  - "internal/store/docs.go"
  - "internal/store/tasks.go"
  - "plugins/claude/lode/skills/**"
  - ".claude/skills/**"
---

# Keep enumerations in skills in sync with the code

Skills list closed sets of values: task kinds, task states, rule kinds, edges,
doc statuses, document header keys and more. Nothing checks those lists against
the code. A value added to a migration or to `ns/*.ttl` therefore leaves every
skill that lists the set wrong, and the next agent follows it.

**When you change a set in the code**

Update every skill that lists it in the same change. Find them with the table
below, then `grep` the skill trees for the old and new values. A set is
changed by a migration's CHECK constraint, a SKOS scheme in `ns/concept.ttl`,
a property in `ns/ontology.ttl`, or a Go constant set. Task kinds are
generated: the `lode:writing-docs` skill's "The `ns/` ontology" section says
how.

**When you edit a skill that lists a set**

Check the list against the canonical source in the table, not against another
skill. A skill that names only some values must say so ("for example"). It
must not read as the full set.

**Prefer pointing to copying**

A new skill should name the canonical source or a generated reference, not
copy the list. Prose that states a rule lives in one file, and every other
file points to it. A skill cannot point to a file outside its own directory,
so when a skill and a repo file both need the prose, the skill owns it.
Commands and flags have a generated reference:
`plugins/claude/lode/skills/worklode/references/commands.md`, generated as
`docs/agent-surfaces.md` describes.

**Where each set is defined, and which skills list it**

The table names files, not lines, because lines move. "Skills" means
`plugins/claude/lode/skills/` unless the path starts with `.claude/skills/`.

| Set | Canonical source | Skills that list it |
|---|---|---|
| Task kinds | `ns/concept.ttl` (`wlc:TaskKind`), `ns/task-kinds.ttl`; generated into `internal/ns/gen.go` | `worklode/SKILL.md`, `worklode/references/entities-and-edges.md`, `writing-docs`, `next`, `start-agent-loop`, `.claude/skills/filing-follow-ups` |
| Kinds a plan may mint, plan task keys | `internal/designdoc/plantasks.go` | `writing-docs` |
| Task states | `internal/model/task.go`; latest state migration in `deploy/base/migrations/` | `worklode/SKILL.md`, `worklode/references/entities-and-edges.md`, `worklode/references/webhooks.md`, `writing-docs`, `done` |
| States every workflow has, entries a workflow may allow | `internal/workflow/workflow.go` | `worklode/SKILL.md`, `worklode/references/entities-and-edges.md` |
| Task priorities, concerns | `internal/model/task.go` | `writing-docs`, `worklode/SKILL.md`, `.claude/skills/filing-follow-ups` |
| Reserved done references | `internal/model/donerefs.go` | `working-under-worklode` |
| Rule kinds and ref infixes | `ns/concept.ttl`, `internal/designdoc/resolve.go`, `internal/refkind/refkind.go` | `writing-docs`, `worklode/SKILL.md`, `worklode/references/specs-and-docs.md`, `worklode/references/entities-and-edges.md`, `consolidate-specs`, `splitting-specs-into-plans` |
| Rule statuses | `rules` CHECK constraint in `deploy/base/migrations/`; `internal/store/rules.go` | `worklode/references/specs-and-docs.md` |
| Rule edges | `ns/ontology.ttl`; `rule_edges` CHECK constraint; `internal/store/ruleedges.go` | `writing-docs`, `worklode/SKILL.md`, `worklode/references/entities-and-edges.md`, `worklode/references/specs-and-docs.md`, `splitting-specs-into-plans`, `tidy-tasks` |
| Task edges | `ns/ontology.ttl`; task edge CHECK constraint | `worklode/SKILL.md`, `worklode/references/entities-and-edges.md`, `writing-docs` |
| Doc edges | `ns/ontology.ttl`; doc edge CHECK constraints | `worklode/SKILL.md`, `worklode/references/entities-and-edges.md` |
| Doc kinds, doc statuses | `ns/concept.ttl`; `docs` CHECK constraints | `writing-docs`, `worklode/SKILL.md`, `worklode/references/specs-and-docs.md`, `plan-spec`, `splitting-specs-into-plans`, `consolidate-specs`, `.claude/skills/reseed-project`, `.claude/skills/follow-up` |
| Document header keys (create and import only) | `internal/designdoc/frontmatter.go`, `internal/designdoc/refs.go` | `writing-docs` (`worklode/references/specs-and-docs.md` points to it) |
| Planning-gap outcomes | `internal/designdoc/todo.go`, `internal/designdoc/coverage.go` | `start-agent-loop`, `spec-coverage`, `.claude/skills/reseed-project` |
| Artifact, runtime event, approval, review, inbox and actor kinds | `ns/concept.ttl`; CHECK constraints in `deploy/base/migrations/` | `worklode/SKILL.md`, `worklode/references/entities-and-edges.md` |

When you add a set to a skill, or a skill starts or stops listing one, update
this table in the same change.
