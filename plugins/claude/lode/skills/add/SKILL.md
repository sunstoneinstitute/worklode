---
name: add
description: File a new Worklode task from a short problem description, after sorting out its kind and confirming a summary
argument-hint: "<what is wrong or what needs doing>"
disable-model-invocation: true
allowed-tools: Bash(lode *)
---

Invocation arguments: $ARGUMENTS

The arguments are the user's description of the problem. Turn it into one task.
Do not start the work; this command only files it.

Use the `lode:writing-docs` skill's "Filing a task" section for the rules.
It covers the duplicate check, the kinds, the gap each kind needs, governing
rules and the body. This command adds the conversation around them.

**Step 1: check for a duplicate.** If an open task already covers the
problem, point the user at it and stop.

**Step 2: pick the kind and fill its gap.** Infer the kind. Ask the user
only when the description fits two kinds. If the description lacks what the
kind needs (a repro for a bug, governing rules for a feature, an automation
note for a chore), ask for it in one round of questions. Accept "I don't know"
as an answer. Do not file a `rally` here: assemble it by hand.

**Step 3: draft, then confirm.** Show the user the title, kind, priority,
project and body you intend to file, and ask them to confirm or correct it.
Do not run `lode task add` before they answer.

**Step 4: file it.**

```bash
lode task add --title "<title>" --kind <kind> --body-file - --json <<'BODY'
<body>
BODY
```

Add `--priority`, `--project`, `--parent` or `--follow-up-to` when they apply.
Repeat `--governed-by <rule-ref>` for each known governing rule. This records
requirements as task links; a spec mentioned only in prose does not.
Report the new task's id.
