# User story tasks

Copied from the Worklode backbone on 2026-12-31. The backbone holds the current text: `lode show <ref> --inline`.

---

## WL-1888  Rename the rule kind capability to userstory

```text
project:  worklode
priority: medium
kind:     feature
state:    ready
assignee: -
governed by: WL-RULE-46  One actor per person (project invariant)
governed by: WL-RULE-142  Vocabulary versus machine (project invariant)
governed by: WL-RULE-201  Anchor permanence (project invariant)
governed by: WL-RULE-1306  Canonical URLs (project invariant)
governed by: WL-RULE-1321  The honesty rule (project invariant)
governed by: WL-RULE-1349  One model across packages (project invariant)
governed by: WL-RULE-1793  Minted tasks are planned and governed (project invariant)
governed by: WL-RULE-1823  Tools act through the API (project invariant)
governed by: WL-RULE-1837  No MCP authorization code without consent (project invariant)
governed by: WL-RULE-1850  Markdown fields (project invariant)
governed by: WL-RULE-1882  Approved reviewers are locked (project invariant)
governed by: WL-RULE-1898  A task never complies with and acts on one rule (project invariant)
governed by: WL-RULE-1941  The pane only reads (project invariant)
```

WL-REQ-1642 replaces the kind `capability` by `userstory`, and the code on `main` still has the old name.

The owner said on 2026-12-31 that work on user stories is under way elsewhere and not merged yet. Look for that branch before starting; this task is a duplicate once it lands.

To build: one migration changes the kind of every `capability` rule, and the old name is refused from then on. A migrated rule keeps its number, text, status and edges. Its ref prints as `WL-US-<n>`, and `US` resolves any rule by its number wherever a rule ref is read.

After it lands: `internal/store/progressstories.go` reads both names and can drop `capability`.

---

## WL-1889  Show progress by user story

```text
project:  worklode
priority: medium
kind:     feature
state:    ready
assignee: -
parent:   WL-1192  Report coverage, progress and search by capability (ready)
governed by: WL-RULE-46  One actor per person (project invariant)
governed by: WL-RULE-142  Vocabulary versus machine (project invariant)
governed by: WL-RULE-201  Anchor permanence (project invariant)
governed by: WL-RULE-1306  Canonical URLs (project invariant)
governed by: WL-RULE-1321  The honesty rule (project invariant)
governed by: WL-RULE-1349  One model across packages (project invariant)
governed by: WL-RULE-1793  Minted tasks are planned and governed (project invariant)
governed by: WL-RULE-1823  Tools act through the API (project invariant)
governed by: WL-RULE-1837  No MCP authorization code without consent (project invariant)
governed by: WL-RULE-1850  Markdown fields (project invariant)
governed by: WL-RULE-1882  Approved reviewers are locked (project invariant)
governed by: WL-RULE-1898  A task never complies with and acts on one rule (project invariant)
governed by: WL-RULE-1941  The pane only reads (project invariant)
```

The owner asked on 2026-12-31 that the Progress page focuses on requirements and user stories. WL-REQ-1844 (draft) describes the view: one row per accepted user story, one cell per requirement or catalogue that refines it, a last row "No user story", a switch between the two views, `GET /api/v1/projects/{id}/progress?by=userstory` and `lode doc progress --by userstory`.

This is the Progress part of WL-1192. Its coverage and search parts stay there.

edges:
  WL-1889 childOf WL-1192

---

## WL-1192  Report coverage, progress and search by capability

```text
project:  worklode
priority: medium
kind:     feature
state:    ready
assignee: -
progress: 0/1 children closed
governed by: WL-RULE-46  One actor per person (project invariant)
governed by: WL-RULE-142  Vocabulary versus machine (project invariant)
governed by: WL-RULE-201  Anchor permanence (project invariant)
governed by: WL-RULE-1306  Canonical URLs (project invariant)
governed by: WL-RULE-1321  The honesty rule (project invariant)
governed by: WL-RULE-1349  One model across packages (project invariant)
governed by: WL-REQ-1642  Rule kinds (v3, rule now v6)
governed by: WL-RULE-1793  Minted tasks are planned and governed (project invariant)
governed by: WL-RULE-1823  Tools act through the API (project invariant)
governed by: WL-RULE-1837  No MCP authorization code without consent (project invariant)
governed by: WL-RULE-1850  Markdown fields (project invariant)
governed by: WL-RULE-1882  Approved reviewers are locked (project invariant)
governed by: WL-RULE-1898  A task never complies with and acts on one rule (project invariant)
governed by: WL-RULE-1941  The pane only reads (project invariant)
```

WL-REQ-1642 v3: "Coverage, progress and search report by capability, so a feature with no capability rule is visible only through the spec that arranges it."

Needs WL-1191 (the capability kind) first.

Build:
1. Coverage: report each capability with its covered/gap state, derived from the requirements and catalogues refining it.
2. Progress page (internal/progress, WL-SPEC-85 readers: the templ page, the SPA, `lode doc progress`): group by capability alongside the existing spec grouping.
3. Search (store.Search, `lode search`): surface the capability a hit rolls up to, and allow filtering by it.

edges:
  WL-1192 followUpTo WL-1191
  WL-1889 childOf WL-1192

Referenced by:
  WL-1889  body  line 3

---

## WL-1191  Add the capability rule kind

```text
project:  worklode
priority: medium
kind:     feature
state:    deployed_prod
assignee: -
governed by: WL-RULE-46  One actor per person (project invariant)
governed by: WL-RULE-142  Vocabulary versus machine (project invariant)
governed by: WL-RULE-201  Anchor permanence (project invariant)
governed by: WL-RULE-1306  Canonical URLs (project invariant)
governed by: WL-RULE-1321  The honesty rule (project invariant)
governed by: WL-RULE-1349  One model across packages (project invariant)
governed by: WL-REQ-1642  Rule kinds (v3, rule now v6)
governed by: WL-RULE-1793  Minted tasks are planned and governed (project invariant)
governed by: WL-RULE-1823  Tools act through the API (project invariant)
governed by: WL-RULE-1837  No MCP authorization code without consent (project invariant)
governed by: WL-RULE-1850  Markdown fields (project invariant)
governed by: WL-RULE-1882  Approved reviewers are locked (project invariant)
governed by: WL-RULE-1898  A task never complies with and acts on one rule (project invariant)
governed by: WL-RULE-1941  The pane only reads (project invariant)
```

WL-REQ-1642 v3 adds a sixth rule kind, `capability`. The code knows five.

Build:
1. Migration: add 'capability' to rules_kind_check.
2. designdoc.RuleKinds and RuleKindCapability, model comments, wlc:capability in ns/concept.ttl, ontology.ttl text, regenerate internal/ns/gen.go.
3. `lode rule set --kind capability` refused with 409 when an accepted plan covers the rule, same as invariant, definition and principle.
4. Coverage: a capability is never a planning gap itself. It counts as covered when every requirement and catalogue refining it (transitively) is covered. Check docplanning.go:444 and rules.go:821 for kind filters.

Out of scope: reporting coverage, progress and search by capability. File that separately if wanted.

The v3 removal of the WL-CL- spelling already landed in #910.

edges:
  WL-1192 followUpTo WL-1191
  WL-1193 followUpTo WL-1191

Referenced by:
  WL-1192  body  line 3

---

## WL-1193  A capability nothing builds is not covered

```text
project:  worklode
priority: medium
kind:     bug
state:    deployed_prod
assignee: -
governed by: WL-RULE-46  One actor per person (project invariant)
governed by: WL-RULE-142  Vocabulary versus machine (project invariant)
governed by: WL-RULE-201  Anchor permanence (project invariant)
governed by: WL-RULE-1306  Canonical URLs (project invariant)
governed by: WL-RULE-1321  The honesty rule (project invariant)
governed by: WL-RULE-1349  One model across packages (project invariant)
governed by: WL-REQ-1642  Rule kinds (v4, rule now v6)
governed by: WL-RULE-1793  Minted tasks are planned and governed (project invariant)
governed by: WL-RULE-1823  Tools act through the API (project invariant)
governed by: WL-RULE-1837  No MCP authorization code without consent (project invariant)
governed by: WL-RULE-1850  Markdown fields (project invariant)
governed by: WL-RULE-1882  Approved reviewers are locked (project invariant)
governed by: WL-RULE-1898  A task never complies with and acts on one rule (project invariant)
governed by: WL-RULE-1941  The pane only reads (project invariant)
```

WL-REQ-1642 v4: a capability is covered only when at least one requirement or catalogue refines it (directly or transitively) and all of them are covered. Store.CapabilityCovered (internal/store/covers.go, from #916) returns true when nothing refines it. Fix it and extend TestCapabilityCoveredRollsUp with the no-refiner case.

edges:
  WL-1193 followUpTo WL-1191

---

## WL-1458  Backfill refines edges so every rule has an ancestor chain

```text
project:  worklode
priority: high
kind:     chore
state:    ready
assignee: -
governed by: WL-RULE-46  One actor per person (project invariant)
governed by: WL-RULE-142  Vocabulary versus machine (project invariant)
governed by: WL-RULE-201  Anchor permanence (project invariant)
governed by: WL-RULE-1306  Canonical URLs (project invariant)
governed by: WL-RULE-1321  The honesty rule (project invariant)
governed by: WL-RULE-1349  One model across packages (project invariant)
governed by: WL-REQ-1367  Rule scope (v2, rule now v4)
governed by: WL-RULE-1793  Minted tasks are planned and governed (project invariant)
governed by: WL-REQ-1814  Rule ancestor context (v1)
governed by: WL-RULE-1823  Tools act through the API (project invariant)
governed by: WL-RULE-1837  No MCP authorization code without consent (project invariant)
governed by: WL-RULE-1850  Markdown fields (project invariant)
governed by: WL-RULE-1882  Approved reviewers are locked (project invariant)
governed by: WL-RULE-1898  A task never complies with and acts on one rule (project invariant)
governed by: WL-RULE-1941  The pane only reads (project invariant)
```

WL-REQ-1814 shows and indexes a rule with its ancestor context, the lead sentence of every rule it reaches over `refines`. Most rules have no `refines` edge yet, so search hits and closures lack the context that says which feature a rule belongs to.

On 2026-11-05, 505 live WL rules that are neither definitions nor roots had no outgoing `refines` edge: 400 requirements, 89 catalogues, 12 invariants and 4 informative. Of the 785 such rules instance-wide, 706 were accepted and 79 were drafts. DP (275) and HDB (5) have the same gap and need their own tasks.

Steps:

1. List the gap: every live rule except definitions, capabilities and principles with no outgoing `refines` edge (`lode show <rule> --json`, edges where `type` is `refines` and `from` is the rule).
2. Per feature, find or write the root, a capability or principle whose lead sentence names the subject concretely (WL-REQ-1814). Check the 48 existing WL roots first.
3. Link each rule to its nearest wider rule with `lode rule link <rule> --refines <parent>`. Never add a `needs` edge to a rule already linked by `refines`. A rule that only makes sense under its spec heading gets the parent that heading stands for.
4. Fix lead sentences that do not name their subject while you are there (WL-REQ-1367 test 6).

Done when every live WL rule except definitions and roots refines another rule, and `lode rule lint` reports no new problems.

Referenced by:
  WL-1561  body  line 46
