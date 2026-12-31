# User story rules

Copied from the Worklode backbone on 2026-12-31. The backbone holds the current text: `lode show <ref> --inline`.

---

## WL-REQ-1642  Rule kinds

```text
kind:     requirement
status:   accepted
version:  6
updated:  2026-12-28T22:24:15Z
arranged: WL-SPEC-77#sec-4.11 (depth 3, v6)
governs:  WL-1461 rule accept error prints WL-RULE-n for a requirement (WL-REQ-n) (ready, manual, v4)
governs:  WL-1193 A capability nothing builds is not covered (deployed_prod, manual, v4)
governs:  WL-1192 Report coverage, progress and search by capability (ready, manual, v3)
governs:  WL-1191 Add the capability rule kind (deployed_prod, manual, v3)
governs:  WL-1124 Gate verdict prints WL-RULE-n for a trailer that said WL-REQ-n (deployed_prod, gate, v2)
governs:  WL-926 Model non-normative rules so they are never a planning gap (ready, manual, v1)
governs:  WL-934 Rule kinds and WL-REQ refs (deployed_prod, manual, v1)
governs:  WL-981 lode rule set --kind informative does not refuse a rule an accepted plan covers (deployed_prod, manual, v1)
needs:    WL-RULE-1382 Approval (manual)
needs:    WL-RULE-1406 Covers (manual)
needs:    WL-RULE-1491 Plan (manual)
needs:    WL-RULE-1496 Project (manual)
needs:    WL-RULE-1512 Rule (manual)
needs:    WL-RULE-1525 Spec (manual)
needs:    WL-RULE-1534 Task (manual)
references: WL-REQ-1295 Normative text lives only in rules (derived)
references: WL-REQ-1301 Existing specs migrate once (derived)
references: WL-REQ-1368 Definitions and glossaries (derived)
refines:  WL-REQ-1295 Normative text lives only in rules (manual)
refines:  WL-REQ-1301 Existing specs migrate once (manual)
wasDerivedFrom: WL-REQ-165 Sections and anchors (manual)
needs:    WL-REQ-1844 Progress by user story (manual, incoming)
needs:    WL-REQ-1845 Search by user story (manual, incoming)
references: WL-REQ-164 The store (derived, incoming)
references: WL-REQ-247 Instance grammar (derived, incoming)
references: WL-REQ-1367 Rule scope (derived, incoming)
references: WL-REQ-1638 Every anchored section is a design rule (derived, incoming)
references: WL-REQ-1654 Ref format for documents, rules, milestones and deliverables (derived, incoming)
references: WL-REQ-1844 Progress by user story (derived, incoming)
references: WL-REQ-1845 Search by user story (derived, incoming)
references: WL-REQ-1945 Renaming a ref (derived, incoming)
references: WL-REQ-1975 User story fields (derived, incoming)
refines:  WL-REQ-1975 User story fields (manual, incoming)
```

Every rule has exactly one kind, and each kind states one kind of obligation:

| Kind | Ref | Obligation | A reviewer checks it | Planning |
|---|---|---|---|---|
| `requirement` | `WL-REQ-<n>` | a plan builds it once (see **Requirement**) | directly against the change | a gap until an accepted plan covers it |
| `catalogue` | `WL-REQ-<n>` | a set of entries with one shape, where every entry answers the same question. A plan builds its entries | by membership: the change adds, removes or alters an entry | a gap until an accepted plan covers it |
| `invariant` | `WL-RULE-<n>` | a property that holds in every state, with the checks that enforce it. Binds every task in its project and is never finished | against the state, not the change | never covered, never a gap |
| `definition` | `WL-RULE-<n>` | one term, one meaning, in one scope (WL-REQ-1368) | whether the term is used as defined | never covered, never a gap |
| `principle` | `WL-RULE-<n>` | a design stance that other rules `refine`. Not checkable on its own | through its refiners only | never covered, never a gap |
| `userstory` | `WL-US-<n>` | something a persona can do with the system, and why: the subject that the rules refining it build. Not checkable on its own | through its refiners only | never covered directly, only through the rules that refine it (see **User story coverage**) |

**Requirement.** After a plan has built a requirement, its tests hold the behavior and the rule still states what the behavior must be.

**Catalogue.** Examples are a command tree, a metric table, an error table and a state list. A catalogue is distinguished from a list of unrelated decisions by its shape. A table whose entries have different shapes or answer different questions is several requirements, or one requirement with an illustrative table. Two catalogues in one body are two rules.

**Invariant**

An invariant controls state: it is violated by a state the system reaches, whatever change got it there. So it is enforced by checks at the writes that could break it, such as:

- a 409 on an actor collision
- a refused unarrange of an entry with deeper entries
- a refused self-approval

Those checks are part of the invariant, not separate rules.

**User story or principle**

Both are parents that other rules `refine`:

- A user story names who wants to do what, and why ("As someone who does not use a terminal, I want to manage Worklode from an MCP client, so that I can file and shape work").
- A principle names a stance on how the system does things ("never pick a project silently").

A user story may refine a wider user story. The persona may be a group of agents: agents are users too, so behaviour that a coding agent uses directly, such as a CLI command, JSON output, an MCP tool or a hook, is user-facing and can have a user story ("As a coding agent, I want to read progress as JSON, so that I see what a person sees"). Behaviour that serves no one persona, such as metrics, route guards and packaging, stays a requirement, catalogue or invariant and needs no user story.

**User story coverage.** A user story is covered when at least one requirement or catalogue refines it, directly or through other refiners, and every one of them is covered. A user story nothing builds is not covered. Coverage, progress and search report by user story, so a feature with no user story is visible only through the spec that arranges it.

**The name.** Text always says "user story", never "story" alone, because at Sunstone a story is something the institute publishes.

**Rationale.** Rationale is not a kind: a rule's body may end with a short rationale paragraph, and it never stands alone.

**Retired kinds**

- `informative` is retired. Background that other rules refine is a `principle`; background that nothing refines is template text of the spec (WL-REQ-1295). Existing informative rules are reclassified once (WL-REQ-1301); the kind still resolves on read until then.
- `capability` is replaced by `userstory`. One migration changes the kind of every `capability` rule, and the old name is refused from then on. A migrated rule keeps its number, text, status and edges, and its ref prints as `WL-US-<n>`.

**Changing the kind of a covered rule.** A rule that an accepted plan covers stays a requirement or catalogue: `lode rule set <ref> --kind invariant|definition|principle|userstory` is refused with 409 until the plan is withdrawn or superseded.

**Refs.** The kind sets the ref's infix (`REQ`, `RULE` or `US`), and all kinds share the `RULE` counter, so the number alone identifies the rule. Any infix resolves any rule by its number: `WL-REQ-<n>`, `WL-RULE-<n>` and `WL-US-<n>` with the same number are the same rule wherever a rule ref is read, including refs in document text. Output always prints the infix of the rule's current kind, so reclassifying a rule changes how its ref is printed and breaks no reference.

**Two obligations.** A rule that both builds something and binds later work holds two obligations: split it into a requirement and an invariant.

---

## WL-REQ-1975  User story fields

```text
kind:     requirement
status:   draft
version:  1
owner:    stig
updated:  2026-12-28T15:59:43Z
needs:    WL-REQ-1976 Project personas (manual)
references: WL-REQ-1367 Rule scope (derived)
references: WL-REQ-1642 Rule kinds (derived)
references: WL-REQ-1814 Rule ancestor context (derived)
refines:  WL-REQ-1642 Rule kinds (manual)
```

A `userstory` rule (WL-REQ-1642) carries four fields beside its heading and body. Three of them together read "As a <persona>, I want to <goal>, so that <outcome>":

| Field | Holds | Example |
|---|---|---|
| persona | a reference to one of the project's personas: who does the work | Sysadmin |
| goal | text: what the persona wants to do, in the persona's words and naming no implementation | automate account setup |
| outcome | text: what is gained, and by whom when that is not the persona. It never restates the goal | users don't have to think about access |
| beneficiaries | optional: references to the project's personas who gain the outcome | User |

**Beneficiaries.** The persona who does the work is not always the one who gains from it. When the field is empty, the persona is the beneficiary. When it is set, it names everyone who gains, so it includes the persona only if the persona gains too. A query for what a persona gets returns the user stories where it is a beneficiary, whoever does the work.

**Missing beneficiary.** When the beneficiaries field is empty and the outcome names another of the project's personas, in singular or plural and in any case, the write succeeds with a warning that asks whether that persona is a beneficiary. `lode rule lint` reports the same. It is only a warning, because an outcome can mention a persona who gains nothing.

**Versions.** The fields belong to the rule version, like the heading and body: changing one on an accepted user story makes the next draft version.

**Missing fields.** A draft may lack any field. Accepting a user story version that lacks persona, goal or outcome is refused with 409 naming the missing fields. A rule migrated from `capability` stays accepted without them, and `lode rule lint` reports it until they are filled in.

**Unknown persona.** A write that names a persona the rule's project does not list, as persona or beneficiary, is refused with 422. The project's personas are a project setting, so adding one is a separate write.

**Lead sentence.** The sentence the fields form is the user story's lead sentence (WL-REQ-1367), so ancestor context (WL-REQ-1814) prints it above every rule below the user story. The body holds only what the sentence leaves out, and may be empty.

**Examples.** The body may give examples as Given, When and Then steps. They illustrate the user story; the requirements below it state the behaviour.

Rationale: free-form requirements often leave out who a feature is for and why. Persona and beneficiaries are references so that a query can list everything a change affects for one group of users, including work that others do for them.

---

## WL-REQ-1976  Project personas

```text
kind:     requirement
status:   draft
version:  1
owner:    stig
updated:  2026-12-28T15:59:00Z
needs:    WL-REQ-124 Approvals table and states (manual)
needs:    WL-REQ-1605 The Crew: roles, lead and deputy (manual)
references: WL-REQ-124 Approvals table and states (derived)
references: WL-REQ-1605 The Crew: roles, lead and deputy (derived)
references: WL-REQ-1608 Approval gates (derived)
references: WL-REQ-1877 Replacing a project's Crew list (derived)
refines:  WL-REQ-77 Project keys and task ids (manual)
needs:    WL-REQ-1975 User story fields (manual, incoming)
```

A project's personas are a project setting: the short list of groups of people or agents its user stories are written for, kept beside horizon, `done_state` and Crew.

**What a persona holds**

| Field | Holds |
|---|---|
| id | a slug, unique in the project and fixed once created, such as `coding-agent` |
| name | the text a user story prints after "As a", such as "Coding agent" |
| description | one or two sentences saying who belongs to the group and what they need |

A persona belongs to one project. Two projects that serve the same group each list it. A persona is not an actor: it has no credentials, holds no work, and one actor can match several personas. It is not a Crew role either: a Crew role says who holds a duty on the project, while a persona describes a group with shared goals. The same person can have both.

**Agents are users.** A group of agents is a persona on the same terms as a group of people. Using what the project builds, building it and operating it are different use cases, and each can have its own persona. So a project that coding agents build or use can list them, as one persona or as several when their goals differ, such as an agent that implements a task and an agent that reviews one. A persona may work for its own benefit or for another persona's.

**Who may change the list.** Anyone with project write access may propose a change. The project lead, the deputy (WL-REQ-1605) or an instance admin approves it. A change written by one of those three takes effect at once, without review. Everyone with project read may read the list, and a write from anyone without project write answers 403.

**Reading and writing.** `GET /api/v1/projects/{id}/personas` returns the list in its stored order, any open proposals, and `can_approve`, which is true for the lead, the deputy and admins. `PUT` on the same path sends the whole new list, as the Crew list does (WL-REQ-1877). When `can_approve` is true the list is replaced in one transaction and the answer is 200. Otherwise the list stays as it is, the new list is stored as a proposal, and the answer is 202 with that proposal. `lode project set <project> personas --file <json>` does the same from the CLI and says which of the two happened. The project Settings page has a Personas form beside its Crew form, and shows open proposals there.

**Proposals.** A proposal is an `awaiting` row in the approvals table (WL-REQ-124), so it shows in the awaiting queue and is decided on the surfaces every approval uses (WL-REQ-1608). Its deciders are the lead, the deputy and admins, checked when the decision is made. Approving it replaces the list. User stories cannot use a proposed persona until then. A proposal records the list it was made from: if the list has changed since, approving it is refused with 409 and the proposer sends it again.

**Renaming.** Changing a name or description changes how every user story that uses the persona reads. It makes no new version of those user stories.

**Removing.** A change that leaves out a persona used by a live user story, as its persona or a beneficiary, is refused with 422, listing those user stories. The check runs when the change is sent and again when a proposal is approved.

Rationale: keeping the list in one place, owned by the project, stops each author from inventing another name for the same group. Open proposals let whoever writes a user story ask for a missing persona, and the approval keeps the list short.

---

## WL-REQ-1844  Progress by user story

```text
kind:     requirement
status:   draft
version:  2
owner:    stig
updated:  2026-12-28T10:14:53Z
arranged: WL-SPEC-85#sec-4 (depth 2, v1)
needs:    WL-REQ-1335 Derivation (manual)
needs:    WL-REQ-1642 Rule kinds (manual)
references: WL-REQ-1335 Derivation (derived)
references: WL-REQ-1642 Rule kinds (derived)
refines:  WL-REQ-1334 What the page shows (manual)
```

The project Progress page reports by user story as well as by spec (WL-REQ-1642). `GET /projects/{id}/progress?by=userstory` shows one row per accepted `userstory` rule in the project in place of the spec rows, and a switch above the groups moves between the spec view and the user story view.

A user story row has the same four columns as a spec row: the user story's rule ref (the row's only link, to the rule page), its heading, a strip, and the next act. The strip has one cell per live requirement and catalogue that refines the user story, directly or through other refiners, in rule number order. Each cell takes the state WL-REQ-1335 derives for a section that arranges only that rule. The row lands in a group, and picks its next act, by the same conditions as a spec row, with one addition: a user story nothing builds has an empty strip, lands in Needs planning, and shows the next act `nothing builds it`, because WL-REQ-1642 counts it as not covered. The expanded row lists the plans that cover its cells and a table of the cells: rule ref, heading, state, covering plans.

A last row, `No user story`, holds the requirements and catalogues that reach no user story over `refines`, so work outside every user story stays visible in this view. In the user story view the four counts count user story rows, and the section bar counts each rule once even when it sits under two user stories.

`GET /api/v1/projects/{id}/progress?by=userstory` and `lode doc progress --by userstory` return the same `model.ProjectProgress`, carrying `UserStories` where the spec view carries `Specs`.

---

## WL-REQ-1845  Search by user story

```text
kind:     requirement
status:   draft
version:  1
owner:    stig
updated:  2026-12-28T10:14:54Z
needs:    WL-REQ-1642 Rule kinds (manual)
needs:    WL-REQ-1714 Fusion and filters (manual)
references: WL-REQ-1642 Rule kinds (derived)
references: WL-REQ-1714 Fusion and filters (derived)
refines:  WL-REQ-261 Search surfaces (manual)
```

Corpus search (`GET /api/v1/search` and `lode search`) names the user stories each hit belongs to and filters by them (WL-REQ-1642). A hit's user stories are the `userstory` rules reached over `refines` from the hit's rules: for a document section, the rule the section arranges; for a task, the rules that govern it through a `manual` or `gate` link, leaving out the invariants every task inherits. A skill hit has none.

`model.SearchHit` carries `UserStories`, a list of rule refs, empty when the hit reaches none. The route takes `userstory=<rule ref>`, repeatable, and `lode search` takes `--userstory <rule ref>`. Either keeps only hits that reach at least one named user story, applied inside both arms like the kind and project filters (WL-REQ-1714), so the limit is not spent on hits the filter would drop. `lode search` prints a hit's user story refs after its title.

---

## WL-REQ-1832  Kind aliases

```text
kind:     catalogue
status:   draft
version:  2
updated:  2026-12-28T10:14:54Z
arranged: WL-SPEC-88#sec-8 (depth 2, v1)
covered:  WL-PLAN-158 (executed)
governs:  WL-1216 The /mcp endpoint (deployed_prod, plan, v1)
governs:  WL-1217 The tool dispatcher and metrics (deployed_prod, plan, v1)
governs:  WL-1218 Pure: the project handle (deployed_prod, plan, v1)
governs:  WL-1219 Pure: spoken refs (deployed_prod, plan, v1)
governs:  WL-1220 Pure: kind aliases (deployed_prod, plan, v1)
governs:  WL-1221 Pure: tool results and the page cursor (deployed_prod, plan, v1)
governs:  WL-1222 Pure: the project matcher (deployed_prod, plan, v1)
governs:  WL-1223 The tracer: project tools (deployed_prod, plan, v1)
governs:  WL-1224 e2e and docs (deployed_prod, plan, v1)
needs:    WL-REQ-240 SKOS schemes (manual)
needs:    WL-REQ-1701 The `ns/` source files and generation (manual)
refines:  WL-RULE-1819 The Worklode MCP server (manual)
needs:    WL-REQ-1833 The file tool (manual, incoming)
```

The Worklode MCP server's tools accept the words people say for a kind and file the item as that kind:

| Says | Files as |
|---|---|
| bug, defect, problem, issue, broken | task / bug |
| feature, enhancement | task / feature |
| chore, cleanup, maintenance, housekeeping, upgrade | task / chore |
| spike, experiment, investigation, prototype | task / spike |
| decision, question, choice | task / decision |
| review | task / review |
| design task | task / design |
| spec, specification, design doc, design document, ADR | doc / spec |
| plan, implementation plan | doc / plan |
| requirement, rule | rule / requirement |
| user story, userstory, capability | rule / userstory |
| invariant, definition, principle, catalogue | rule / that kind |

Two words are no alias, so a tool given one asks:

- "design" alone could mean the task kind or a spec.
- "story" alone could mean a user story or a story Sunstone publishes.

---

## WL-REQ-1654  Ref format for documents, rules, milestones and deliverables

```text
kind:     requirement
status:   accepted
version:  3
updated:  2026-12-28T22:24:15Z
arranged: WL-SPEC-77#sec-7.6 (depth 3, v3)
covered:  WL-PLAN-31 (withdrawn)
covered:  WL-PLAN-66 (withdrawn)
covered:  WL-PLAN-106 (withdrawn)
governs:  WL-1758 Reserve every ref type as a project key (deployed_dev, manual, v3)
needs:    WL-RULE-1491 Plan (manual)
needs:    WL-RULE-1496 Project (manual)
needs:    WL-RULE-1525 Spec (manual)
needs:    WL-RULE-1534 Task (manual)
references: WL-REQ-1642 Rule kinds (derived)
references: WL-REQ-1650 7aa A spec number keeps its meaning (derived)
references: WL-REQ-1653 References carry the section (derived)
wasDerivedFrom: WL-REQ-168 Stored bodies carry no header (manual)
needs:    WL-REQ-77 Project keys and task ids (manual, incoming)
needs:    WL-REQ-1357 Resolving a reference (manual, incoming)
references: WL-REQ-77 Project keys and task ids (derived, incoming)
```

The shorthand is the short form of a reference to a document, rule, milestone or deliverable: `<PROJECTKEY>-<TYPE>-<n>`. Examples: `WL-SPEC-77`, `WL-PLAN-145`, `WL-REQ-1654`.

**Pattern.** `<PROJECTKEY>` matches `[A-Z][A-Z0-9]{1,9}`, and `<n>` matches `\d+`. `<TYPE>` is one of the types registered in `internal/refkind/refkind.go`. Code that reads a shorthand builds its pattern from that registry, so a new type is added in one place.

**Type**

| `<TYPE>` | Names |
|---|---|
| `SPEC`, `PLAN` | a document. The type is verified against the document's kind |
| `ADR` | a retired ADR (architecture decision record). It resolves to its successor spec (WL-REQ-1650) |
| `REQ`, `RULE`, `US` | a rule; `US` is short for user story. Any of the three resolves any rule by its number (WL-REQ-1642) |
| `MILE` | a milestone |
| `DEL` | a deliverable |

**Fragment.** A reference to a document may end in `#sec-<anchor>` or `#rule-<n>` (WL-REQ-1653), as in `WL-SPEC-77#rule-1654`.

**Number.** `<n>` is an integer with no zero padding. Each project has one counter each for specs, plans, rules, milestones and deliverables. A spec and a plan may therefore share a number, and `<TYPE>` selects between them. `lode doc add` allocates the next free number. An explicit `--number` is legal for reserving or importing and is collision-checked against the same counter.

**Reserved keys.** Every `<TYPE>` is a reserved project key, so a task id such as `REQ-1654` can never be mistaken for part of a shorthand such as `WL-REQ-1654`.

---

## WL-REQ-1814  Rule ancestor context

```text
kind:     requirement
status:   accepted
version:  1
owner:    stig
updated:  2026-12-03T09:44:42Z
governs:  WL-1458 Backfill refines edges so every rule has an ancestor chain (ready, manual, v1)
needs:    WL-REQ-1367 Rule scope (manual)
references: WL-REQ-257 Chunking (derived)
references: WL-REQ-1367 Rule scope (derived)
refines:  WL-REQ-1367 Rule scope (manual)
needs:    WL-REQ-257 Chunking (manual, incoming)
references: WL-REQ-257 Chunking (derived, incoming)
references: WL-REQ-1367 Rule scope (derived, incoming)
references: WL-REQ-1975 User story fields (derived, incoming)
refines:  WL-REQ-1367 Rule scope (manual, incoming)
```

A rule's ancestor context is the lead sentence of every rule it reaches over `refines`, from the root down to the rule's direct parent. Each entry is one line, `<rule ref> "<heading>": <lead sentence>`, where the lead sentence is the first sentence of that rule's current body (WL-REQ-1367). The walk follows `refines` edges upward until it reaches rules that refine nothing, and lists a rule reached twice only once, so a cycle cannot loop. `specDependsOn`, `buildDependsOn` and `references` edges are not part of it, and neither is any spec that arranges the rule. Ancestor context never carries a spec ref: a spec arranges the rule, so naming the spec in the rule's context would make the graph cyclic.

Two readers print it above the rule's own text: the corpus index, in the context header of each chunk of the rule (WL-REQ-257), and `lode show <rule> --inline`. The index's content hash for a rule includes the current version of each ancestor, so editing an ancestor re-embeds every rule below it.

Rationale: a rule is found by search on its own, for example the top matches for a proposed task, with no spec around it. Its ancestors say what system and feature it governs, so a short rule stays findable and readable without repeating its parent.

---

## WL-REQ-1367  Rule scope

```text
kind:     requirement
status:   accepted
version:  4
updated:  2026-12-28T02:27:55Z
arranged: WL-SPEC-77#sec-4.3 (depth 3, v4)
covered:  WL-PLAN-149 (executed)
governs:  WL-1562 Decide how term edges recognise a term in rule text (completed, manual, v3)
governs:  WL-1458 Backfill refines edges so every rule has an ancestor chain (ready, manual, v2)
governs:  WL-1429 Task state as activities, with delivery as tasks (ready, manual, v2)
governs:  WL-1230 Split needs and dependsOn into spec-time, build-time and run-time dependency (completed, manual, v2)
governs:  WL-1032 Rule closure: lode show --closure and GET /rules/{id}/closure (deployed_prod, plan, v1)
governs:  WL-1033 Definition rules, term pages and the glossary specs (deployed_prod, plan, v1)
governs:  WL-1034 Corpus pass, kinds: apply the five kinds to every live rule (deployed_prod, plan, v1)
governs:  WL-1035 Corpus pass, splits: one decision group per rule, WL-SPEC-72 to 76 (deployed_prod, plan, v1)
governs:  WL-1036 Corpus pass, splits: WL-SPEC-77 to 81 (deployed_prod, plan, v1)
governs:  WL-1037 Corpus pass, splits: WL-SPEC-82 to 86 (deployed_prod, plan, v1)
governs:  WL-1038 Corpus pass, definitions: mint a definition for every undefined term (deployed_prod, plan, v1)
governs:  WL-1039 Corpus pass, edges: write refines and needs, then report the closures (deployed_prod, plan, v1)
governs:  WL-1040 lode rule lint: the corpus report as a command (deployed_prod, plan, v1)
governs:  WL-1041 Guidance: kinds, edges and closure in the authoring surfaces (deployed_prod, plan, v1)
needs:    WL-RULE-1424 Edge (manual)
needs:    WL-RULE-1491 Plan (manual)
needs:    WL-RULE-1512 Rule (manual)
needs:    WL-RULE-1518 Section (manual)
needs:    WL-RULE-1525 Spec (manual)
needs:    WL-RULE-1529 Subject (manual)
needs:    WL-RULE-1534 Task (manual)
needs:    WL-RULE-1542 Verdict (manual)
references: WL-REQ-1295 Normative text lives only in rules (derived)
references: WL-REQ-1640 Rule edges, manual and derived (derived)
references: WL-REQ-1642 Rule kinds (derived)
references: WL-REQ-1814 Rule ancestor context (derived)
references: WL-REQ-1901 Dependencies (derived)
refines:  WL-REQ-1640 Rule edges, manual and derived (manual)
refines:  WL-REQ-1814 Rule ancestor context (manual)
refines:  WL-REQ-1901 Dependencies (manual)
wasDerivedFrom: WL-REQ-1640 Rule edges, manual and derived (manual)
wasDerivedFrom: WL-REQ-1901 Dependencies (manual)
constrains: WL-REQ-1640 Rule edges, manual and derived (manual, incoming)
needs:    WL-REQ-1814 Rule ancestor context (manual, incoming)
needs:    WL-REQ-1857 Classifiers (manual, incoming)
needs:    WL-REQ-1901 Dependencies (manual, incoming)
needs:    WL-REQ-1902 Rule dependency edges (manual, incoming)
references: WL-REQ-1295 Normative text lives only in rules (derived, incoming)
references: WL-REQ-1301 Existing specs migrate once (derived, incoming)
references: WL-REQ-1640 Rule edges, manual and derived (derived, incoming)
references: WL-REQ-1678 Spec headings and the spec write gate (derived, incoming)
references: WL-REQ-1814 Rule ancestor context (derived, incoming)
references: WL-REQ-1857 Classifiers (derived, incoming)
references: WL-REQ-1901 Dependencies (derived, incoming)
references: WL-REQ-1902 Rule dependency edges (derived, incoming)
references: WL-REQ-1975 User story fields (derived, incoming)
refines:  WL-REQ-1814 Rule ancestor context (manual, incoming)
wasDerivedFrom: WL-REQ-1901 Dependencies (manual, incoming)
```

A rule is sized so that a reader with the rule and its context closure, and nothing else, can decide whether a change complies. Six tests size a rule, each fact has one owner, and the corpus has targets instead of a rule count.

**Context closure**

The context closure of a rule A is A plus every rule reachable from it over `refines` and `specDependsOn` (WL-REQ-1901). Three edges matter here, each with an inferred inverse:

| Edge | Meaning | In the closure | Inverse |
|---|---|---|---|
| `A refines B` | A narrows B, where B is a principle or a wider rule | yes | `refinedBy` |
| `A specDependsOn B` | A cannot be applied without a fact or term B states, and A does not narrow B | yes | `specDependencyOf` |
| `A references B` | B helps a reader and is not needed to apply A | no | `referencedBy` |

An author puts a term's `definition` in the closure by marking the term in the text, `[[<term>]]`, which derives the edge (WL-REQ-1640).

`lode show <rule> --closure` and `GET /api/v1/rules/{id}/closure` read a rule with its closure. A spec arranges rules, never closures: a spec that wants a rule's context visible arranges those rules too.

**The six tests**

Six tests size a rule. They are the acceptance criteria for a rule version and the checklist a reviewer of a spec applies to each rule it arranges.

1. **It decides something.** A rule is one of the five kinds (WL-REQ-1642). Anything else is template text of the spec (WL-REQ-1295): heading shells, overviews, motivation, non-goals, deferral and "designed, not built" pointers, plan indexes, open questions. For the less clear cases:
   - A verification checklist that restates another rule's behaviour as tests is template text, or a `references` target if it has a row of its own.
   - A design written out but not built is a rule if it decides something; "not built" is status, not kind.
   - A heading whose body disagrees with it is a finding for the reviewer to report. It does not decide whether the text is a rule.
   - A parent that defines several terms is one `definition` per term plus the parent's own decision, if it has one.
2. **It is self-contained over its closure.**
   - **References:** no reference by position (`§N`, "section N", "above"). Needed context is a `refines` or `specDependsOn` edge and optional context is `references`.
   - **Terms:** every term the rule uses in its defined sense is marked, so its `definition` is in the closure, or is defined in the rule itself. An unmarked word is read in its everyday sense.
   - **Facts:** a fact lives in one rule, its owner. A rule that needs the fact has a `specDependsOn` edge to the owner and does not restate it.
3. **It is not too big.** A rule is one decision group: decisions that share one subject and one check. Split where the subject or the check changes.
   - **One subject** means the decisions govern the same thing: one command, one catalogue, one state machine, one route, one invariant.
   - **One check** means a reviewer asks the same question of every part. A catalogue always passes, because every entry answers the same question. All the checks that enforce one invariant count as one check.
   - **Storage, API and CLI** of one feature are three subjects: three rules, each needing the model rule.
   - **A surface block** is a subject when it states a fact of its own (a route's body, a flag's default). A surface sentence that only names where the rule shows is not.
   - **A one-off repair procedure** beside an invariant is a requirement with a `specDependsOn` edge to the invariant.
   - **Length is not a test:** a one-subject, one-check rule over 300 words is a prompt to look for a hidden second subject.
4. **It is not too small.** A rule is too small when it cannot be applied without restating its parent and it is the parent's only refiner. Merge it into the parent. The signal is restatement; a rule with one context edge is usually a leaf requirement that needs one model rule, and the count alone is a report, not a verdict.
5. **A spec does not add a rule's context.** A rendered spec shows only the rules it arranges, not the other rules in their closures.
6. **Its lead sentence names its subject.** The first sentence of the body says which Worklode feature, surface or term the rule governs and reads correctly alone, so it never stands on "the server", "a tool" or "it". A rule found by search with no spec around it must still say what it governs.
   - A root, a rule that refines nothing, states in its lead sentence the capability or stance its refiners build on, because that sentence is the ancestor context they are read and indexed with (WL-REQ-1814).
   - A body never opens with a table or a list: a sentence first says what the entries are.

**Facts have one owner**

A fact is a value a rule states as true: a name, a default, a shape, a state list, a behaviour. Its owner is the rule whose subject it is: the header rule owns the header's value, and the page rule that sends the header has a `specDependsOn` edge to the header rule.

Two rules that state one fact with different values get a `conflictsWith` edge until the one that is not the owner is fixed; the pair is a finding against the spec, filed as a `decision` task governed by both rules.

**Targets, not a count**

The corpus is not sized by its number of rules. It is sized by these:

- no rule over one decision group
- the 90th percentile closure under 2000 words
- zero `conflictsWith` pairs
- zero unresolved term marks
- about forty rules per spec

A spec over that is carrying more than one subject and splits.
