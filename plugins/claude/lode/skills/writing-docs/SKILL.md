---
name: writing-docs
description: Use when creating or editing a Worklode spec, rule, plan or task, or editing ns/*.ttl — "write a new spec", "add a plan", "lode doc add", "file a task", "lode task add", "task body", "lode task edit", "what goes in the frontmatter", "covers vs implements", "NO-SPEC", "renumber the sections", "add a rule", "lode rule add", "arrange rules", "edit a rule", "governedBy", "amend a spec", "supersede a rule", "{#sec-N} anchors", "add a wl: property", "SKOS concept", "is spec NNN implemented" — and for the spec/plan/task model (design tasks, minted tasks, why groupings are queries not rows). For splitting one spec across a numbered plan series, use lode:splitting-specs-into-plans instead.
---

# Authoring specs, plans, rules and tasks

**Load the `lode:writing-style` skill before you write any prose.** That
covers rule bodies, spec text, plan prose and task bodies. This skill covers
the Worklode model and commands. `lode:writing-style` covers how the text
reads: plain words, and structure instead of walls of text.

Documents live in the Postgres backbone, not in the git tree — no
`docs/specs/`, no `docs/plans/`, no file to open, no pre-commit hook.
A spec is an **arrangement of rules**: each anchored section carries a rule
with its own ref, text, status and version history. The arrangement supplies
reading order, depth and anchors. A plan is governed by the rules its `covers`
entries reach and declares the tasks that undertake them; its prose creates
no rules. Accepting the plan gives its minted tasks governing rule links.

**Design work starts from rules** (WL-REQ-1300). Find the rules a change
touches, change them with `lode rule`, and touch a spec only to change its
arrangement. Write plans, and a new spec's first draft, with `lode doc`.
This skill covers authoring syntax. For rule inspection, versions, pins,
lineage and refactor maps, read the `lode:worklode` skill's
`references/specs-and-docs.md`.

## Where a document lives, and how it gets there

Draft the markdown in a scratch file, with an optional header (see "Metadata
and edges live in rows"), then:

```bash
lode doc lint <file>                                # local lint: anchors, plan ## Tasks
lode doc add --kind <spec-or-plan> --slug <slug> --file <file>   # creates it, draft
lode doc edit <ref> --file <file>            # replace a draft's body, or a plan's at any status
lode doc edit <ref> --file <file> --note "why"   # amend an accepted spec in place (WL-REQ-171)
lode doc edit <ref> --file <file> --substantive  # same, judged substantive: reviewers are asked again
lode doc revise <ref>                        # open a candidate revision on an accepted doc
lode doc revise <ref> --file <file>          # update the open candidate's body
lode doc revise <ref> --accept               # land the candidate as the doc's next version
lode doc revise <ref> --discard              # withdraw it unlanded: owner or its author
lode doc submit <ref>                        # mints the review task; the last approval then accepts it
lode doc accept <ref>                        # owner-gated; a plan's accept mints its tasks
lode doc set owner <actor> <ref>             # owner-gated; move one document to another owner
lode doc transfer --from <actor> --to <actor>  # move every document one actor owns
lode doc reviewers add <actor>... <ref>      # owner-gated; keeps the reviewers already assigned
lode doc reviewers remove <actor>... <ref>   # owner-gated; an approved reviewer is locked
```

Read one back with `lode show <ref>` (`WL-SPEC-77`, `WL-SPEC-77#sec-11`, or
`-s <anchor>`), or `lode doc show <ref> --json` for the body plus parsed
sections and edges. `lode show <ref> --inline` folds every in-force amendment
and supersession into the section it acts on. `lode doc list`, `lode doc
versions <ref>`, and `lode doc todo <ref>` (what's left before a spec counts
as fully planned and executed) round out the reading surface; `lode doc
lint` with no argument reports the whole corpus's dangling references,
unlike `lode doc lint <file>`, which only lints one local file.

The scratch file is an editor buffer, not a copy of record — nothing reads
it once the command above succeeds. `lode doc edit` replaces a draft's body,
and a plan's at any status (plans are edited in place — WL-REQ-172). On an
accepted spec it is WL-REQ-171's in-place amendment, and the server
gates it mechanically: an edit that changes a `wl:`/`wlc:` term, a code
span or fenced block, an acceptance-criteria section, or a section that open
work already points at is refused, naming the rule. That edit goes through `lode doc revise` instead:
open a candidate, edit it, `--accept` to land it or `--discard` to drop it.
An amendment that passes the gates needs `--note` saying what changed and
why, or `--substantive`, which asks the document's reviewers again and marks
the sections it touched.

**The backbone assigns the number, not you.** Never hand-create a file for a
document, and never read the next number off filenames. The corpus lives in
the backbone (WL-REQ-180), so a draft that has no file anywhere still holds its
number. `lode doc list` is the authority.

## Author rules, arrange them into specs

**A rule is found and applied on its own.** Search returns rules with no spec
around them, for example the top matches for a proposed task, and the reader
must be able to tell from the rule and its ancestors what it governs. So state
the requirement, keep its rationale and exceptions beside it, and reference
other rules by ref when they constrain it. A spec only gives reading order; a
plan carries the implementation steps.

**Search before you write.** Run `lode search --include-drafts <what the task
changes>` and read the top rules. If one already governs the change, edit or
refine it instead of adding a rule beside it: duplicate rules are where spec
churn starts. Search hides drafts by default, and a draft spec is exactly where
an overlapping rule may already be waiting.

```bash
lode search --include-drafts <query>         # find the spec sections a change touches
lode rule list --doc <spec-ref>              # a spec's arrangement, in order
lode show <rule-ref> --closure               # a rule and the context it needs
lode rule referrers <rule-ref>               # what points to a rule; read it before changing or withdrawing one
lode rule add --heading <text> --file <body> [--kind <kind>] [--tag <t>]  # new draft rule, arranged in no spec
lode rule edit <rule-ref> --file <body>      # rewrites the draft, or adds the next draft; --heading
lode rule accept <rule-ref>                  # owner only; every accepted spec arranging it moves to it
lode rule arrange <spec> <rule-ref>          # place it; --after or --under <ref|sec-N>
lode rule unarrange <spec> <rule-ref>        # take it out of the spec; the rule stays
```

Withdraw, split or merge rules with `lode rule link` and `lode rule supersede`
(see "Amendment and supersession" below). Removing a rule from a spec does not
withdraw it.

Specs arranging a rule show its accepted version, with a pending marker,
until the owner runs `lode rule accept`. A draft rule version is mutable;
accepted text is preserved in version history.

A spec write (`lode doc add`, `lode doc edit`, `lode doc revise --file`) is an
editing convenience that writes rules. `lode doc show <ref> --editable` prints
each anchored heading with its rule ref, `## 3. Leases {#sec-3 rule=WL-REQ-<n>}`,
and the write accepts that form back: the heading arranges that rule there,
and changed text under it is a rule edit. A heading with no `rule=` matches the
spec's own rules by anchor and heading, then heading alone, then anchor alone;
an unmatched one becomes a new rule. A rule the write leaves out is
unarranged, not withdrawn. Copying text into a new spec without `rule=` does
not establish shared identity.

Every rule has exactly one kind, and each kind states one obligation
(WL-REQ-1642). The kind sets its ref's infix:

| Kind | Ref | Obligation | A reviewer checks it | Planning |
|---|---|---|---|---|
| `requirement` | `WL-REQ-<n>` | a plan builds it once; afterwards its tests hold the behavior | directly against the change | a gap until an accepted plan covers it |
| `catalogue` | `WL-REQ-<n>` | a set of entries with one shape, each answering the same question (command tree, metric table, error table, state list); a plan builds its entries | by membership: the change adds, removes or alters an entry | a gap until an accepted plan covers it |
| `invariant` | `WL-RULE-<n>` | a property that holds in every state, with the checks that enforce it; binds every task in its project | against the state, not the change | never covered, never a gap |
| `definition` | `WL-RULE-<n>` | one term, one meaning, in one scope | whether the term is used as defined | never covered, never a gap |
| `principle` | `WL-RULE-<n>` | a design stance other rules `refine`; not checkable on its own | through its refiners only | never covered, never a gap |
| `userstory` | `WL-US-<n>` | something a persona can do with the system, and why; the rules refining it build it | through its refiners only | never covered directly; covered when at least one requirement or catalogue refines it and every one is covered |

A user story names what a persona can do and why ("As someone who does not
use a terminal, I want to manage Worklode from an MCP client, so that I can
file and shape work"); a principle names a stance on how ("never pick a project
silently"). A persona may be a group of agents. A user story may refine a wider
user story. Write "user story" in text, never "story" alone; `userstory` is the
kind's value.

New rules are requirements. Set another kind with
`lode rule set <rule-ref> --kind <kind>`.
A rule an accepted plan covers stays a requirement or catalogue. Rationale is
not a kind: it ends the body of the rule it explains. Background nothing
refines is template text of the spec, not a rule. The number alone names the
rule: `WL-REQ-<n>`, `WL-RULE-<n>` and `WL-US-<n>` all resolve, and output prints
the current kind's infix. A rule that both builds something and binds later
work is two rules: split it into a requirement and an invariant.

### Edges and the context closure

Link rules with `lode rule link <a> --<edge> <b>` (`lode rule unlink` removes
it):

| Edge | Meaning | In closure |
|---|---|---|
| `--refines` | A narrows B, a principle or wider rule | yes |
| `--spec-depends-on` | A cannot be applied without a fact or term B states; A does not narrow B | yes |
| `--references` | B helps a reader and A does not need it | no |
| `--build-depends-on` | A's governed code needs B's governed code on main | no |
| `--deploy-depends-on` | A's governed output needs B's governed output deployed first | no |

Text that names a rule ref also yields a derived `references` edge. The other
edges are `--amends`, `--constrains`, `--conflicts-with` and `--derived-from`.

A rule's **context closure** is the rule plus everything reachable over
`refines` and `specDependsOn` (an older edge may still read `needs`). Read it
with `lode show <rule-ref> --closure`. A spec arranges rules, never closures:
arrange the context rules too if the spec should show them.

### Every rule has an ancestor chain

A rule is shown and indexed with its **ancestor context** (WL-REQ-1814): the
lead sentence of every rule it reaches over `refines`, nearest first. That
chain is what tells a search hit which feature it belongs to, so:

- Every rule except a definition `refines` a wider rule or a root. Definitions
  are leaves and need no parent.
- A **root** is a `userstory` or `principle` that refines nothing. Its lead
  sentence names the subject concretely and reads correctly alone, because it
  is printed above every rule below it: "lode-server runs an MCP server that
  lets people manage Worklode tasks, documents and rules from Claude Code,
  claude.ai and Cowork without the `lode` CLI."
- A spec heading is not a parent. When rules sit under a heading with no rule
  of its own, write the root that heading stands for and `refines` it.
- Editing a root's lead sentence changes how every rule below it reads and
  re-embeds them all. Keep it stable and factual.

### Checklist for a new rule

A rule is sized so a reader with it and its closure can decide whether a change
complies. Apply the six sizing tests (WL-REQ-1367) before submitting:

1. **It decides something.** It is one of the six kinds. Overviews,
   motivation, non-goals, plan indexes and open questions are template text.
2. **It is self-contained over its closure.** No reference by position ("§N",
   "above"); needed context is a `refines` or `specDependsOn` edge. Every term
   it uses is a `definition` in its closure or defined in the rule. A fact
   lives in one rule, its owner, and rules that need it have a `specDependsOn`
   edge to the owner.
   **No island rules.** A rule's heading and spec position are not context.
   A rule that only makes sense under its spec heading ("Tool results", "The
   token endpoint") is missing its parent: `refines` the wider rule or root,
   or merge it into a rule it already needs.
3. **It is not too big.** One subject and one check. Storage, API and CLI of one
   feature are three rules, each needing the model rule.
4. **It is not too small.** If it cannot be applied without restating its
   parent and is the parent's only refiner, merge it into the parent.
5. **Arrangement does not pull context.** A rendered spec shows the rules it
   arranges and nothing else.
6. **Its lead sentence names its subject.** The first sentence says which
   Worklode feature, surface or term the rule governs and reads correctly
   alone: "An MCP tool reaches data only through `/api/v1`", never "A tool
   reaches data…". A body never opens with a table or list; one sentence first
   says what the entries are.

Then read the rule the way search finds it, with `lode show <rule> --inline`
and nothing else open. It fails if any of these hold:

- the subject is "the server", "a tool", "the page", "it" with no feature named;
- a table or list opens the body;
- it points by position: "§N", "above", "this spec", "see Designed, not built"
  (`lode rule lint` reports these as `positional-reference`);
- the body is a pointer ("Deferred; see …") with nothing to decide.
- it is a wall of text: several subjects in unbroken paragraphs (apply the
  `lode:writing-style` skill's structure rules).

Write example refs in rule text as placeholders (`<rule ref>`), never as a real
ref: every real ref in a body becomes a derived `references` edge.

Two rules stating one fact with different values get a `conflictsWith` edge
until the non-owner is fixed.

### Definitions and the glossary

A `definition` rule holds one term. `lode rule terms [--project <id>]` lists a
project's definitions with their term slugs, and
`lode rule set <ref> --concept <iri>` attaches the `ns/concept.ttl` IRI it
defines (definitions only). Term pages are `/projects/<proj>/term/<slug>`.
Every project has a `glossary` spec of definitions, one term each. The instance
glossary is the `glossary` spec (`WL-SPEC-87`) of the project named by the
server setting `glossary_project` (`--glossary-project`,
`LODE_GLOSSARY_PROJECT`). A term resolves to the project's definition first,
then the instance's; a project definition that narrows an instance term
`refines` it. `lode rule lint [--project <id>]` reports closure sizes,
unresolved term marks, conflicts and positional references.

Use `spec` for new durable design, including rationale previously written as
an ADR. Existing ADR references remain valid. Preserve accepted section
anchors even though the rule has its own identity. Removing prose alone does
not redirect task governance.

## Metadata and edges live in rows

A stored body carries no YAML header (WL-REQ-168). A document's metadata is
`docs` columns, and its edges are `doc_edges` rows owned by the document.
`lode doc show <ref> --json` returns both.

**A header is transport, read once.** `lode doc add` accepts an optional
header at the top of the input file, and `lode doc import` reads one when the file has it. The
create path turns it into rows and stores the body without it. Every later
body write (`lode doc edit --file`, `lode doc revise --file`) refuses a body
that opens with a header. After creation, change metadata with `lode doc edit
<ref> --title` or `--issued`, and edges with `lode doc link` and `lode doc
unlink`.

**A plan always declares its coverage.** Give it `covers` edges to the
requirements it builds, or `covers: NO-SPEC` (WL-REQ-200) when nothing governs
it. An absent `covers` reads as a forgotten one. Each entry is a plain
reference: a `covers` edge means the plan builds the whole requirement, with
no levels. See `lode:splitting-specs-into-plans` for the cases that used to
be expressed with a coverage level: splitting a rule the plan only partly
builds, invariants, definitions, principles and user stories.

Header keys are ontology property local names (WL-SPEC-77, WL-SPEC-78,
WL-SPEC-79). A key with no term behind it means the ontology is missing one,
so do not invent one. An unknown key is an error.

| Key | On | Meaning | After creation |
|---|---|---|---|
| `status` | spec, plan | ignored by `lode doc add`, which creates every document as `draft`. Only `lode doc import` reads it (none stated means `draft`; stating one needs admin), and takes `draft`, `accepted`, `stale` (plan), `superseded` (spec), `withdrawn` or `executed` (plan). `proposed` is retired: a document under review stays `draft` | `lode doc submit`, `accept` |
| `issued` | spec | `YYYY-MM-DD` of first publication | `lode doc edit --issued` |
| `covers` | plan | scalar or list of requirement refs (`WL-REQ-<n>`), spec-section references, or whole-document references this plan builds in full; a section or document entry skips invariants, definitions, principles and user stories, a direct ref to one is refused; `coverage:`/`fullCoverageWith:` are refused | `lode doc link --covers` |
| `implements` | plan | retired spelling of `covers`; still parses, reported as retired. A header carrying both is an error | none |
| `defers` | plan | list of `{spec, to}`: a section this plan hands off, and the document expected to cover it (WL-REQ-204) | `lode doc link --defers --owner` |
| `requires` | any | list of references; plain dependency, no ordering semantics | `lode doc link --requires` |
| `blockedBy` | plan | list of plans whose whole execution runs before this one's (WL-REQ-169), declared on the later plan | `lode doc link --blocked-by` |
| `wasDerivedFrom` | spec | scalar reference (provenance) | `lode doc link --derived-from` |
| `artifact` | any | catalog address(es) (`bigquery://…`, `gs://…`) this document is verified by (WL-RULE-121); declares additively | none |
| `isRequiredBy`, `blocks` | none | inverse spellings, refused, naming `requires` or `blockedBy` (WL-REQ-1288) | none |
| `amends`, `amendedBy`, `replaces`, `isReplacedBy` | none | refused. Amendment and supersession are rule edges, see below | `lode rule link`, `lode rule supersede` |

A retired `task` key still parses but nothing reads it. Find a plan's minted
tasks with `lode task list --plan <plan>`.

## References resolve by slug, not filename

A reference names a document, and there is no file for it to point at.
Resolution tries, in order: an **exact slug match** in the project (the bare
slug from `lode doc add --slug`, e.g. `covers: execution-backbone`); the
**`WL-SPEC-N` shorthand** (`<PROJECTKEY>-SPEC|PLAN-<n>`, WL-REQ-199, e.g.
`WL-SPEC-77`, `WL-PLAN-7` — the only form that crosses projects,
e.g. `CMS-SPEC-4` from inside `WL`); then a **bare corpus number** (`25`, not
`025`), only when nothing else matched and exactly one live spec
carries it. Append `#sec-N` to any of these to narrow to a section. The `adr`
kind is retired: every former ADR is a spec, and a `<KEY>-ADR-<n>` ref
resolves to that successor spec (WL-REQ-1357).

**A filename does not resolve.** `042-secret-templates.md` is neither a slug
nor a bare number — the trailing text after the digits makes matching it to
spec 042 a risky guess, so the number arm refuses it. It doesn't error, it
just silently fails to resolve and sits as an unresolved external ref
instead of an edge. This exact mistake has already produced dangling edges
in the corpus — check `edges_in` on `lode doc show <ref> --json`, or run
`lode doc lint`, rather than assume a `covers:`/`requires:` line did what you
meant. (A cross-project shorthand naming a project this instance can't
reach is `unresolved` too, but for a different reason: nothing in the
referring project can repair that one.)

## Section anchors

Every numbered heading in a spec carries a `{#sec-N}` anchor —
`## 2. Lease lifecycle {#sec-2}`, `### 2.1 Renewal {#sec-2.1}`. Depth is
capped at 3 levels (H2/H3/H4); a heading deeper than that is legal content
but takes no number and no anchor — it belongs to its nearest anchored
ancestor. `lode doc lint <file>` checks numbering, anchors, and depth
before you post, and `--update-section-anchors` on `lode doc add` or `lode
doc edit` fixes what it reports: it renumbers the headings and rewrites their anchors from the
structure, so inserting a section does not mean editing every number below
it by hand. It is refused on an accepted document.

**Numbers and anchors are derived (WL-REQ-165).** The server numbers a
spec's entries in reading order when it renders it, so inserting, moving or
unarranging a section renumbers the ones after it, on a draft or an accepted
spec alike. Whatever numbers a write carries, the stored arrangement keeps
only position and depth. An unnumbered section takes a slug anchor
(`## Open questions {#sec-open-questions}`) and keeps it. A rendered rule
heading prints its rule ref: `## 4. Sections and anchors (WL-REQ-165)
{#sec-4}`. The ref is the identity, so cite the rule, never `#sec-4`
(WL-REQ-1791); `<spec>#sec-N` is a locator resolved when it is written. A
rule leaves an accepted spec only through `lode rule unarrange` or `lode rule
supersede`; unarranging from an accepted spec mints a review task.

## Amendment and supersession

Change a requirement with `lode rule edit`. Documents do not amend or replace
each other: rules do (WL-REQ-1644). A header carrying `amends`, `amendedBy`, `replaces` or
`isReplacedBy` is refused.

**Amending** changes how a rule is read without replacing its text.
`lode rule link WL-REQ-A --amends WL-REQ-B` records that rule A amends rule
B, and `lode rule unlink` removes it. `lode show <ref> --inline` reads the
result: a section's own text plus every in-force amendment of its rule,
attributed to the amending rule.

**Superseding** runs through `lode rule supersede --map <file>`: it withdraws
the old rules and writes a `supersedes` edge from each successor. It changes no
document status: close a spec whose rules are all withdrawn with `lode doc
withdraw`. `lode doc list --bare-superseded` lists withdrawn rules with no
successor.

## Filing a task

A free-standing task is one filed with `lode task add`, outside a plan.
Filing one takes five steps: check for a duplicate, pick the kind, fill the
gap that kind needs, link the governing rules, then write the body. The
`/lode:add` command walks a person through the same steps interactively.

**Check for a duplicate first.** Run `lode task list --kind <kind>` and
`lode search <the problem>`. If an open task already covers the problem,
point at it rather than filing a near-duplicate. Mark a duplicate that slipped
through with `lode task duplicate`.

**Pick the kind.** Infer it from the problem. Ask only when it fits two kinds.

| Kind | Use when |
|---|---|
| `bug` | something is broken |
| `feature` | something new is built |
| `chore` | repetitive upkeep |
| `design` | writing or revising a spec or other design document |
| `review` | reviewing a submitted document or change |
| `spike` | an open question to answer before building |
| `decision` | a posed question whose answer is recorded on the task |
| `rally` | no work of its own, only `buildDependsOn` edges to tasks that already exist |

A `rally` is assembled by hand, as the `lode:worklode` skill's "Rally"
section shows. Plans never mint `review`, `spike` or `rally` tasks (see
Declaring a plan's tasks).

**Fill the gap the kind needs.** Each kind has one thing a task is much weaker
without:

- **bug:** how to reproduce it: what was run, what happened, what was
  expected. A bug with no repro is still worth filing. Say in the body that
  the repro is missing, so whoever picks it up finds one first.
- **feature:** the rules that govern it. Find them with `lode search` or
  `lode rule list --doc <spec-ref>`. If no spec covers non-trivial work, say so
  and file a `design` task for the spec instead of, or as well as, the feature.
- **chore:** whether it can be automated away. One line in the body on what
  would remove the need to repeat it.
- Other kinds need nothing extra.

**Link the governing rules.** Pass `--governed-by <rule-ref>` once per rule on
`lode task add`, or add one later with `lode task govern`. The link is what
puts the rule in front of whoever claims the task. A rule named only in the
body creates no link. Accepted invariants govern every task in their project
without a link.

**Write the body.** Open with what the task is about, then one labelled
block per subject (`**Repro**`, `**Done when**`).
Name the files, the test that proves it, and the rules by ref. Other useful
flags are `--priority`, `--parent`, `--follow-up-to` (spun out of another
task) and `--concern` (`completeness`, `performance`, `usability`,
`security`).

```bash
lode task add --title "<title>" --kind <kind> --governed-by <rule-ref> --body-file - --json <<'BODY'
<body>
BODY
```

**Change a task later.** Use `lode task edit <id>` with `--title`,
`--body-file`, `--kind`, `--priority` or `--concern`. Whether to re-body
depends on task state:

- **Open (`ready`, `in_progress`, `in_review`):** re-body it when its scope or
  approach changes. Someone is about to work from the text.
- **Closed (`merged`, `completed`, `deployed_dev`, `deployed_prod`,
  `released`, `abandoned`):** leave it. A finished task is execution fact, and
  a title naming the wrong migration number is history, not an error to
  correct.

## Declaring a plan's tasks

A plan's `covers` names requirement refs (`WL-REQ-<n>`). Spec sections and
whole documents are shorthand for the requirements under them. The store
resolves each entry to requirements when the plan is written and stores a
`covers` edge from the plan to each one, then gives every minted task
`governedBy` links to that set. The project's accepted invariants govern every
task as well, derived when the task is read. Verify the result with
`lode rule list --doc <plan-ref>` and `lode show <task-id> --json`.

A plan body carries exactly one `## Tasks` section, holding nothing but one
`### Task <N> — <title>` subsection per task (em dash; the text after it is
the task's title). `N` runs 1, 2, 3… in document order, no gaps — every part
of a plan series restarts at 1. Each subsection is a YAML metadata fence,
then prose (what to do, which files, the test that proves it), then optional
`- [ ]` steps:

````markdown
### Task 1 — Short imperative title

```yaml
kind: feature
priority: medium
skills:
  - superpowers:test-driven-development
buildDependsOn: [ ]
```

Prose: files to touch, the test that proves it. Then optional `- [ ]` steps.
````

| Key | Required | Default | Values |
|---|---|---|---|
| `kind` | yes | — | `feature`, `bug`, `chore`, `design`, `decision` — never `review`, `spike` or `rally`, which plans don't mint |
| `priority` | no | `medium` | `critical`, `high`, `medium`, `low` |
| `skills` | no | none | skill-registry names; `plugin:skill` is the registry's identity, a bare name resolves while it names one skill |
| `specDependsOn` | no | none | task numbers **in this file** that must decide something before this task can be designed or done |
| `buildDependsOn` | no | none | task numbers **in this file** whose code this task needs on `main` to build or test |
| `deployDependsOn` | no | none | task numbers **in this file** whose output must be deployed before this task's |

The three dependency keys together must not form a cycle (WL-REQ-173).

### Choosing a dependency kind

Use the kind that says why the task waits (WL-REQ-1901). The choice is the same
for a plan key and for `lode task block <id> --by <id> --stage <stage>`:

| Kind | `--stage` | Use when | Holds |
|---|---|---|---|
| `specDependsOn` | `spec` | the other task decides something this one needs | the claim |
| `buildDependsOn` | `build` (default) | this task's code needs the other's code on `main` | the claim |
| `deployDependsOn` | `deploy` | the other's output must run in an environment before this one's does, such as a migration before the code that uses it, or a DNS record in an infrastructure repo before the app | the merge |

A task with only a `deployDependsOn` edge open is ready: claim it, build it and
have it reviewed. Flux wiring that points at an app's manifests is
`buildDependsOn` on the app's task, because the app cannot be deployed until the
wiring exists.

Three waits need a person to confirm them, so none is a `deployDependsOn` edge:

- one that crosses environments, such as dev waiting for prod
- one for a person to run a script
- one where the two changes must not go out in the same deploy, such as dropping
  a column after the code that used it has stopped running

Make each a task of its own that a person completes, and give the dependent a
`buildDependsOn` edge to it. A plan cannot declare a task human-only: run `lode
task edit <id> --human-only` on it once it is minted.

A task's **title is its declaration's identity**: titles must be unique
within the plan, and accepting an edited plan mints only the declarations
with no task yet, leaving every existing task alone (WL-REQ-174). Append a
declaration to add work to an accepted plan; retitle one only to withdraw
that task and declare a new one. Ordering across files (series parts, other
plans) is the document-level `blockedBy` above, never a task
number — `lode doc lint <file>` runs this whole parse first, so a
malformed task block is caught locally.

**A plan may legitimately declare no tasks.** A *coverage-only* plan records
coverage for work already built: it carries at least one `covers` or `defers`
entry and no tasks at all, and accepting it mints nothing. Acceptance is still
what puts the record in force, since the aggregate coverage query counts
accepted plans only (WL-REQ-185). "No tasks at all" is exact — no `## Tasks`
heading, and no heading opening with `Task`/`Tasks` followed by a number. An
empty `## Tasks` section, or a `## Task 1` heading that missed the em-dash
format above, is an authoring mistake and still fails both the lint and the
accept (WL-REQ-174).

## After editing an accepted spec or plan, check what it invalidated

**A minted task's body is a snapshot.** `lode doc accept` copies each
declaration's prose into the task it mints and never looks again, so editing
the document afterwards leaves every existing task carrying the old text.
Re-accepting does not repair it: WL-REQ-174 mints only declarations with no row
yet and never mutates a body. Nothing reports the divergence, so the edit is
not finished until you have walked it yourself:

```bash
lode task list --plan <ref> --status all --json   # every task the plan minted
lode show <task-id> --json                         # the body as minted
lode task edit <task-id> --body-file <file>        # re-body a drifted one
```

Compare each `### Task N` declaration against its task. The join is exact, not
a guess: a minted task records `plan_doc` and `plan_task_key` (the declaration
title), unique together, so a task renamed during execution still points at
the declaration it came from.

Whether to re-body a drifted task depends on its state, as "Change a task
later" under Filing a task says.

Two failure modes worth checking for by hand, since no linter covers them:
**repo paths that stopped resolving** (a deleted doc, a renamed script) —
`lode doc lint` checks doc-to-doc references only — and **numbers assigned
downstream**, migrations above all, where `./scripts/check-migrations.sh`
renumbers on collision and what shipped is rarely the number the plan named.

For a spec or rule edit, inspect the rule's `arranged_in` and `governed_tasks`
with `lode show <rule-ref> --json`. Check task pins and `resolves_to`
successors, and any plans marked stale by a refactor. Use `lode doc todo
<ref>` for remaining planning gaps. Each affected plan has minted task bodies
to compare; a new rule version does not rewrite those snapshots.

## The `ns/` ontology

`ns/` holds the `wl:` ontology extracted from WL-SPEC-77, WL-SPEC-78 and WL-SPEC-79 —
`ontology.ttl` (classes, properties, axioms), `concept.ttl` (SKOS enums),
`shapes.ttl` (SHACL) — the vocabulary the header keys come from and the
parseable form; the specs' own Turtle blocks are illustrative and don't
parse. `ns/` owns the shared schema, the specs own the rationale (WL-REQ-178):
amend the spec first, then mirror the term here (`riot --validate
ns/*.ttl`). Task kinds are generated: edit `ns/concept.ttl` and
`ns/task-kinds.ttl`, run `scripts/nsgen.py`, and write the migration that
moves the `tasks.kind` CHECK constraint, in one commit (see the header of
`internal/ns/gen.go`).

Term names are camelCase: `wl:` properties lowerCamelCase
(`wl:coveringPlan`), classes and concept schemes UpperCamelCase
(`wl:DesignDoc`, `wlc:TaskKind`). Snake_case is reserved for `wlc:` concepts
carrying a stored enum value, like `wlc:docker_image` (spelling the CHECK
constraint's value), so spelling says whether a term names schema or data.

## The spec / plan / task model

WL-SPEC-77, as implemented by the document store.

- A **spec** is a durable document. Writing or revising one is an ordinary
  claimable task (`kind = 'design'`, renamed from `spec` by WL-REQ-176 and
  widened to any design document) that closes on submission for review, not
  on acceptance, a status transition rather than a task state. "Is the spec
  implemented?" is a coverage query, never a task state — don't create
  long-lived umbrella tasks per spec.
- A **plan** is an executable document; its execution is the set of tasks
  minted when the plan is accepted. WL-REQ-174 mints no root row above them,
  grouping them by a reference to the plan document instead — never create a
  free-standing container task; container-ness is inferred from a task's
  `childOf` children (WL-REQ-88).
- **Groupings are queries, not rows** (WL-RULE-162): one plan's tasks = the tasks
  referencing it, everything in a repo set = the project. No sprint concept,
  no container above a plan's tasks — order plans with `blockedBy`.
- Spec → plan decomposition is always an explicit human act; skills may
  offer it, never perform it unasked.
- **The prompt is minted, the act is not** (WL-REQ-109). `lode doc submit`
  emits `wl:DocumentSubmitted` and moves no column — the open review task
  *is* "under review" — and accepting a spec emits `wl:DocumentAccepted`.
  The `doc-lifecycle` subscriber turns each into one task (`review` on
  submission, `design` to decompose the spec on acceptance, both carrying
  `about_doc`, suppressed while an open task of that kind already
  references the document): the subscriber reviews, accepts and plans
  nothing.
- **Submitting states that the owner wants the document accepted**
  (WL-REQ-1659). When the owner submitted the version, its last approval
  accepts it, which mints a plan's tasks. If accepting fails, the
  approval stands, the document stays draft, and the review task says why.
  `lode doc accept` is for a draft nobody has to approve, and for after such a
  failure.
