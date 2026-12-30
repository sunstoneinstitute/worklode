# Does the body editor save what people type?

Two tools that open bodies in the app's own editor, edit them, save them with
the server's own converter and compare what comes back with what was on the
screen. They are run by hand, from the repository root. The app's build, lint
and tests do not run them.

Needed: Go, `pnpm install` done in `web/app`, and for the browser tool a
Playwright with its Chromium on the machine (`require("playwright")` must
work). Nothing talks to a Worklode server or a database.

Both take `--checkout <path>` to test another worktree with this version of the
tools. Start-up prints which save the checkout has: `checked` when
`internal/mdblocks` has `Save`, `unchecked` before that. The tool sends a body
that only a checked save refuses, and stops if the answer does not fit.

## Baseline: four measures, about a minute

```bash
node web/app/sim/baseline.mjs [--seed 1] [--limit 0] [--workers 2] [--verbose]
```

The editor runs in jsdom, on the rule bodies in
`internal/mdblocks/testdata/corpus`. The same seed makes the same edits in
every checkout. Columns:

- `text wrong`: stored, and the text differs from the screen.
- `refused`: the save said no, so nothing was stored.
- `editor threw`: the edit raised an error.
- `edit did nothing`: for example Tab where nothing may nest.
- `text right, rest wrong`: a style, link or block differs.

`--verbose` prints examples.

## Browser simulator

```bash
node web/app/sim/browser.mjs --sessions 1000 --from 1 --workers 2 --out /tmp/run
```

Chromium gets real key, mouse, clipboard, drag and input-method events. A
session opens a body, does 1 to 8 actions, and saves with Ctrl+S or the button.
Each seed is one session; `--from` picks the first.

`--out` keeps `progress.jsonl`, a line for each finished batch. The same command
continues a run that was stopped, and more `--sessions` extend it. Use a new
directory for a new version of the code. Without `--out` nothing is kept.

One session costs about 0.2 seconds of one core, nearly all of it the
editor's own work on each key.

Reading the report:

- `N wrong`: went wrong, and again when run alone in a new page.
- `more went wrong once`: did not repeat alone. Not counted as wrong, but look
  at them.
- `refused`: counted by reason. No text was stored or lost.
- `not done`: actions that could not happen, for example no table in the body.
- Kinds of wrong: `text`, `break`, `block`, `number`, `prop:…`, `style:…` and
  `link` say what differs after a reload. `swallowed`: characters went in and did
  not all appear. `page and document differ`: the page shows something else than
  the editor holds. `threw`: an uncaught error. `will not open again`: the
  editor cannot open what was stored.

After the counts the shortest failures are shrunk to the fewest actions and
blocks. `--shrink 0` leaves that out.

To replay seeds, shrink them and print each step:

```bash
node web/app/sim/browser.mjs --seed 1234,99        # add --short for the shrunk form only
```

A seed holds for one version of these files and one set of bodies, so note the
printed steps too.

What it does not cover: the page around the editor (locks, conflicts, a save in
flight), other browsers, and touch.

## Files

- `page.tsx`, `actions.ts`, `text.ts`: the session, the actions, and the
  invented text they type and paste. Put no text of a live document here: this
  repository is public.
- `shown.ts`: what a person sees, and what counts as a difference.
- `harness.tsx`, `build.mjs`, `cdp.mjs`: the editor on a page of its own, the
  builds, and the browser.
- `bodysave/`: the server's load and save as a small command. It is not one of
  the shipped executables.

Type check: `npx tsc -p sim` in `web/app`.
