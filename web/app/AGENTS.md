# AGENTS.md

Context for whoever (human or agent) picks this project up next. The app is
a React single-page app that the Go backend serves: one `index.html`, with
the router picking the page from the URL. See `README.md` to build and run
it and `FIGMA.md` for how pages are imported from Figma. WL-SPEC-83 is the
design: how Go serves the build, which routes the SPA owns, and the API it
calls.

## Stack

- pnpm 12 (`packageManager` in `package.json`), TypeScript 7 (type
  checking only, `tsc -b`), Vite 8, Vitest + jsdom, Oxlint.
- React 19, TanStack Router (code-based route tree in `src/router.tsx`),
  TanStack Query for server data, MSW for the mock API.
- Tailwind CSS v4 (CSS-based `@theme`, no `tailwind.config.js`), shadcn/ui
  (`radix` base). Font is DM Sans Variable
  (`@fontsource-variable/dm-sans`), matching the Figma file.

## Design tokens (`src/index.css`)

Tailwind v4 config lives entirely in CSS (`@theme inline` + `:root`/`.dark`),
no JS config file. Two rules to keep following:

- **Figma Variables are named 1:1 as CSS custom properties**
  (`--color-text-primary`, `--color-surface`, `--color-highlight`, etc.),
  kept traceable back to the Figma file by name — see `FIGMA.md`. shadcn's
  generic slots (`--background`, `--primary`, `--border`, ...) just point at
  these — don't bypass this and hardcode a shadcn slot directly.
- **No arbitrary pixel values in component `className`s.** Tailwind v4's
  numeric spacing utilities (`gap-13.5`, `w-70`, `min-w-250`, ...) are
  computed dynamically as `calc(var(--spacing) * N)` for *any* N, so
  anything that divides cleanly by the base 4px unit should use that
  instead of `gap-[54px]`-style brackets. For values that don't fit the
  numeric scale (font sizes, corner radii), we added named `@theme` tokens
  instead: `--text-13/15/22` (sizes outside Tailwind's default type scale),
  `--radius-card` / `--radius-panel` (15px / 25px, recurring Figma corner
  radii), `--spacing-page` / `--spacing-panel` (70px / 30px, recurring
  layout constants — the desktop page margin and card/panel padding). Add
  new named tokens the same way rather than reaching for `text-[Npx]` or
  similar.
- A `pl-[12.6%]` and a `w-[calc(100%+40px)]` remain as genuine exceptions —
  the first is a proportional value (not a fixed design-token scale value),
  the second is a computed relationship (2× the mobile page margin for a
  negative-margin bleed trick), not a magic number.

### Dark mode

Real, not a placeholder — both `:root` and `.dark` in `src/index.css` are
filled in from the actual "Worklode Theme" Figma variables table (the user
exported it and shared it directly; FIGMA.md has the story of why this
couldn't be pulled via the Figma API for this file). Don't assume dark mode
is just "invert everything" if you need to add a new token — some things
are intentionally asymmetric:

- `text-light` / `text-dark` are **theme-invariant** — always a light/dark
  value respectively, regardless of overall mode (e.g. white text on the
  always-blue `ProjectSummary` card looks the same whether the app is in
  light or dark mode). Both resolve to the same hex in `:root` and `.dark`.
- `divider-line` flips from a dark navy (light mode) to a *light* gray
  (`#dde1e8`, dark mode) — not a darker shade. This matters because
  `--border`/`--muted` derive from it via `color-mix()`; a light
  divider-line is what actually reads as a subtle line/tint against a dark
  background, and those derived formulas needed no changes to work
  correctly in dark mode as a result.
- `accent` / `accent-warn` / `accent-success` / `button-bg` are identical in
  both modes — brand/status colors, not surface or text colors that need to
  invert for contrast.
- `gradient-start` in dark mode is its own literal value (`#133284`), not
  "= highlight" the way it is in light mode.
- `accent`, `accent-warn`, and `accent-success` are defined as plain CSS
  variables (not exposed via `@theme inline` as Tailwind utilities) because
  Figma's "accent" name collides with shadcn's own `--accent` slot (already
  mapped to `--color-highlight`, used for hover/emphasis states) — exposing
  both under the same utility name would silently let one override the
  other. Reference them via `var(--color-accent-warn)` etc. (see
  `--destructive`, which does this, darker in light mode so it reads as text)
  until something needs a real
  `bg-accent-warn`-style utility, at which point give it a non-colliding
  name.
- Outlines have their own tokens, since WL-REQ-1761 wants 3:1 for them on the
  page and on cards. `border-input` is the outline of anything a person can
  use; `border-border` is for dividers and card edges, and is much fainter.
  `bg-input-fill` is what a control is filled with. `--ring` marks focus: the
  primary blue in light mode, the highlight in dark mode, where the primary is
  1.5:1. Whatever Tab reaches gets an outline in it, 2px clear. A component that
  drops that (`outline-none`) draws `ring-ring/80` in its place, and a ground
  that is blue in both modes sets `[--ring:var(--color-text-light)]`. `TestBrowser`
  measures all of this, and the contrast of text, on the pages it opens at 320px.

The dark-mode toggle (`src/hooks/use-dark-mode.ts`) keeps the choice in
`localStorage` under `worklode.theme` (WL-REQ-1772).

## Icons

Figma uses Material Symbols, weight 300, filled (see `FIGMA.md`). The app
uses a subsetted icon font built with `fantasticon` from individual SVGs,
instead of the full `material-symbols` package (~4MB).

- Source SVGs: `src/assets/icons/*.svg`, from `@material-symbols/svg-300`.
  Google's export uses `viewBox="0 -960 960 960"`. Normalize new ones to
  `viewBox="0 0 960 960"` with a `<g transform="translate(0,960)">`
  wrapper, since some tooling mishandles negative-origin viewBoxes.
- Config: `.fantasticonrc.json`. `pnpm iconfont` writes
  `src/assets/iconfont/wlicon.{css,ttf,woff,woff2}`, imported at the top
  of `src/index.css`, so Vite bundles and hashes the font files. Nothing
  unhashed may live under `/static/`: the server marks it immutable.
- Usage: `src/components/icons.tsx` exports named components
  (`ScheduleIcon`, `ArrowRightIcon`, ...) that render
  `<i className="wlicon-{name}">`. To add an icon: drop the SVG in
  `src/assets/icons/`, run `pnpm iconfont`, add a wrapper export.
- `svgtofont` (used by sunstone-cms) was tried first and looked broken, but
  that was a test-harness problem, not the tool. It would likely work too.

## Layout conventions

Page-specific layout decisions (the header/sidebar margin exceptions, the
mobile bleed-scroll pattern) are documented in `FIGMA.md` alongside the
Figma frames they come from. General technical patterns worth reusing on
any future page:

- The mobile horizontal-bleed-scroll trick: negative margin cancels the
  parent's padding so a row can be dragged edge-to-edge, matching positive
  padding re-adds it as scroll padding so items still start inset. The
  design repo's `ProjectQuickLinks.tsx` has an example.
- Watch for the CSS Grid "1fr won't shrink below content" bug: a plain `1fr`
  track (or a flex child) won't shrink below its content's intrinsic width
  unless it has `min-w-0`. We hit this with the Tasks table (`min-w-[1000px]`)
  forcing the whole page to overflow horizontally at non-1728px widths — fix
  is `min-w-0` on the relevant flex/grid children, or use Tailwind's numeric
  `grid-cols-N` utilities which already wrap tracks in `minmax(0, 1fr)`.
- No page scrolls sideways at 390 pixels, whatever its names are
  (WL-REQ-335). A word too long for its line breaks (`src/index.css`), and
  what stands in a `flex-wrap` row or in a column with `items-start` may shrink
  to its line. A row that does not wrap needs `min-w-0` on the part that holds a
  name. `Badge` cuts a long text and shows all of it on hover, so give it one
  string. A wide table scrolls in its own box.
  `e2e/browser_test.go` opens a few pages with such names.

## Routing

`src/router.tsx` declares every route in code. URLs are real paths
(browser history), and `<Link to="...">` is typed, so a link to a missing
route fails the type check. Any other path renders `NotFound`.
`src/routes.json` lists the same paths for the Go server (WL-REQ-1305), and
`src/router.test.tsx` fails when the tree and the file disagree. Add a page to
both, and to `spaRoutes` in `internal/api/spa_routes.go`, which serves it the
SPA shell (WL-REQ-1303). What the paths do not say:

- `/projects/$projectId` is the Overview, and `/projects/$projectId/progress`
  the Progress page (WL-REQ-1339).
- `/intake` lists the shared ideas and `/ideas/$ideaId/intake` takes one to a
  project. A project that came from an idea shows its stage and sign-offs on its
  Overview.
- `/docs` holds every project's documents and `/deliveries` every project's
  deliverables (`GET /api/v1/deliverables`; no bar destination, `/projects`
  links it).
- `/reviews` is the queue of WL-REQ-1765, `/approvals/$approvalId` one approval
  (WL-REQ-1766), `/projects/$projectId/reviews/$reviewId` a review
  (WL-REQ-1775), and `/drift` the architecture drift (WL-REQ-1362).
- `/projects/$projectId/activity` reads `GET /api/v1/projects/{id}/activity`,
  whose sentences the server writes.
- A rule is at `/projects/$projectId/rule/$n`, and a spec or plan at `/spec/$n`
  or `/plan/$n`, each with a page per version at `/$ver` (WL-REQ-1756,
  WL-REQ-1757). A document with no number is at `/docs/$id` and
  `/docs/versions/$id/$n`.
- A task is at `/projects/$projectId/<its kind>/$n` and at `/tasks/$taskId`
  (WL-REQ-1755; `src/lib/task-kinds.ts` lists the kinds).

A rule, document, task or term has one canonical address
(`/projects/$projectId/rule/$n` and `/$ver`, WL-REQ-1756;
`/projects/$projectId/term/$slug`, WL-REQ-1368), and its Go handler answers it before the app does: it resolves the ref, redirects or answers 404,
and then calls `spaShell`. Such a path is in `spaRoutes` and also in
`spaViaCanonical`, which keeps `registerSPA` from registering it twice.

`src/layouts/RootLayout.tsx` renders what every page shares: `Header` and
`MobileMenu`. The root route's loader fetches `/api/v1/whoami` before any
page renders. A 401 then sends the browser to `/auth/login?next=<this page>`;
any other failure shows `RootError` with Retry. Once a page is open, a 401 never
leads away from it, because that would lose what was typed there.
`SessionNotice` says in the corner that the session has ended, with a link that
signs in in a new tab, until an answer shows that there is a session again. It
asks `whoami` when the reader comes back to the page, and every ten seconds while
nobody is signed in. Then every query that failed with a 401 is read again. A
feature that stops on a 401 outside a query, as the live feed of the Progress page
does, goes on when `pageSession.refusals()` (`src/api/session.ts`) is 0 again.

A page belongs to the person it was loaded for. When `whoami` names somebody else,
`pageSession` deletes the first person's drafts and loads the page again, and
`SessionNotice` tells the new reader why. Until the page has noticed,
`X-Lode-Actor` keeps the server from answering one person's page as another.

`RootLayout` also imports the jump box (Cmd+K, WL-REQ-1246): `src/jump.js` and
`src/jump.css`, which `src/jump.test.ts` tests. The box ignores a prevented
event. BlockNote prevents Cmd+K (insert link) only while its floating toolbar
shows over selected text, so there the link form opens; with only a caret the
jump box does.

Navigation lists live in `src/lib/project-nav.ts`: `GLOBAL_NAV_ITEMS` for the
header and `PROJECT_NAV_ITEMS` for a project's toolbar (WL-REQ-331,
WL-REQ-332). The mobile menu shows both.

Table pages use `validateSearch: coerceSearch` so their sort, filters and
search live in the URL (`src/hooks/use-table-url-state.ts`). The router reads and
writes every query parameter as text (`src/lib/search-params.ts`), so one that no
page knows stays as it came.

## Building a page

`src/components/view/` holds what every read page is made of. Use it before
writing markup of your own:

- `page.tsx`: `Page` (the one `<main>`, its `<h1>`, chips, buttons, fact line
  and tab title), `Section`, `Disclosure` (a native `<details>`), `Fact`,
  `Empty`, and `QueryPage` / `QueryPart` for the loading, not-found and failed
  states of a query.
- `main.tsx`: `Main`, the page's `<main>` for a page that does not use `Page`.
  Never write a bare `<main>`: "Skip to content" in `RootLayout` goes to this one.
- `app-link.tsx`: `AppLink` takes a path the server names. It navigates inside
  the app when `routes.json` has the path and is a plain link otherwise.
  `/rules/<ref>` and `/<ref>` navigate inside too once the ref's page is in
  `routes.json` and its project is loaded (`src/lib/ref-path.ts`), so keep
  handing it those. It is marked `aria-current` only when the caller passes it:
  a navigation entry does, a mention of the open page does not (WL-REQ-331).
  `RefLink` links a bare ref.
- `names.tsx`: `People` and `ProjectLink`, for a person or project the server
  names by id only. A page never shows the bare id where it knows the name.
- `chip.tsx`: `StateChip` for any stored state word, `EvidenceChip` for how a
  state is known, `Chip` for other labels.
- `fact-card.tsx`: `FactCard`, one fact on its own card under a quiet heading.
- `short-list.tsx`: `ShortList`, a list on a card that shows five rows and opens
  the rest.
- `activity-sentence.tsx`: `ActivitySentence`, one recorded event in the server's
  words. The Activity page and the Morning Brief share it.
- `scroll-table.tsx`: `ScrollTable`, a read-only table that scrolls inside its
  own box when the window is narrow.
- `filters.tsx`: `FilterSelect` and `SearchBox`, for a list's filters in the URL.
- `time.tsx`: `Time`, the one way a page writes a time or an age.
- `short-body.tsx`: `ShortBody`, for a Markdown field that is nearly always one
  line, such as a question. Load its blocks for reading.
- `keep-focus.tsx`: `KeepFocus`, around lists whose rows leave when the viewer
  acts on them.
- `two-step-button.tsx`: `TwoStepButton`, for every write that is not a form
  (WL-REQ-1337). It asks in place, shows why a write failed beside the button,
  and draws a write the viewer may not make disabled with its reason: hover
  text for a mouse, a line under it for touch and the keyboard. Where the page
  already prints that reason, pass its element's id as `reasonId`.

A write marks everything read so far as old (`markStale` in
`src/api/query-client.ts`), so any page reads its data again when it next shows.
`useMutation` does this by itself; a write sent any other way calls `markStale`.
A write that changes the page it is on also invalidates that page's own query.

What a person types stays on its page until the server has it:

- A page that has its data keeps it when a later read fails. `QueryPage` and
  `QueryPart` do this. A page that reads `isError` itself looks at `data` first.
- The router keeps a page's state when only a parameter in the address changes.
  So give the part that holds typed text a `key`, the record's id.
  `ProjectLayout` does this for the project.
- A form sends with `useSend` (`src/hooks/use-send.ts`), so that two clicks send
  once, and empties itself only when `send` says that the write went through.
- A form that somebody else's act can take away or fill in stays mounted in one
  place. Its box follows the stored text only until something is typed. Put it
  outside a `QueryPart` whose read may fail.
- An act that is not possible all the time stands in a `More`
  (`src/components/investigation/More.tsx`). Say why it cannot be taken now in
  `gone`: its form then leaves only while nothing is written in it. Otherwise it
  stays, with the reason and a button that discards the text. `More` closes and
  empties its form after the act, and `plain` shows it open, without its line.
- When a form leaves the page all the same, what was written in it goes to the
  `KeepWritten` (`src/components/view/keep-written.tsx`) around it, to copy or
  discard. `Page` and `KeepRefusals` have one. `ActForm`, `ReasonForm` and
  `AnswerForm` hand it over by themselves; any other form uses `useWritten`
  (`src/hooks/use-written.ts`). A form that its reader can close passes
  `onCancel` to `ActForm`, so that a cancelled text is not kept.

A write that failed is one of three things, and the page never says one for
another. `src/api/client.ts` words them, `isUnanswered` and `isSignedOut` in
`src/api/queries.ts` tell them apart:

- A 4xx is the server's own no. Only this one is "refused" or "couldn't", with the
  server's sentence.
- No answer, or a 5xx. Nobody knows whether the write was recorded, so the page
  says that. Everything on screen is read again (`lookAgain`), so the reader sees
  how things stand. `useMutation` does this by itself.
- A 401. Nothing was recorded. The control stays, and works again once the reader
  has signed in in another tab. Every route answers so when nobody is signed in,
  the session-only ones too.

A form that stays on the page after its write, such as the one on an approval, has
to close when the write was recorded and only its answer was lost. Every write in
`src/api/approvals.ts` reads the approval to find out (`sendSurely`). When it
cannot be read yet it throws a `LostAnswer`, whose `recorded` settles once a later
read shows the write. Whatever shows the failure or keeps the words then takes
them back by itself: `useRefusal`, `KeepRefusals`, the corner and `KeepWritten`.
Run what follows a write, its toast or its closing form, in `whenThrough`
(`src/api/queries.ts`), which waits for either.

Show the error where the write was made, and leave it there until the reader acts
again or closes it:

- `useRefusal` (`src/hooks/use-refusal.ts`) holds it and `Refusal`
  (`src/components/view/refusal.tsx`) shows it. `ActForm`, `ReasonForm`,
  `AnswerForm` and `TwoStepButton` do both by themselves. `Refusal` words it with
  `Why` (`src/components/view/why.tsx`), which adds the way to sign in. Use `Why`
  alone where the error stands in the page's own text.
- When the act leaves the page before its answer, the error goes to the
  `KeepRefusals` (`src/components/view/kept-refusal.tsx`) around it, and the
  focus moves there. Without one it goes to the corner of the window
  (`src/lib/corner.tsx`). Put `KeepRefusals` around acts that somebody else's act
  can take off the page: `NextStep` and a deliverable's card have one. Do not key
  such an act by a version or a stage. Give `TwoStepButton` the version as
  `subject`.
- A write from a list, or any other without a place for its error, says it in the
  corner: a mutation does so when its `meta.act` names what it does ("create the
  task"). Give a mutation one or the other, so that no failure is said twice.

A click and the focus belong to what the reader was doing:

- A click counts only for an act that has stood on the page for a moment
  (`useAimed`, `src/hooks/use-aimed.ts`), so the second half of a double click
  never takes the next act. An act that was disabled until now counts as new.
  `ActForm`, `ReasonForm`, `AnswerForm`, `TwoStepButton` and `ConfirmDialog` do
  this by themselves. Name the act in an `ActForm`'s `label`, and give the next
  act another label. Say in `paused` why an act has to wait. Tests set the wait
  to 0 (`src/test/setup.ts`); a script that drives a browser has to wait for it.
- A focus move that comes later than its act asks `watchFocus`
  (`src/lib/focus.ts`) first. An act is over only once the pages it changes are
  read again. By then the reader may be writing in the next field, and stays
  there.

An act by which someone agrees to what they read, such as an accept, an
approval, an answer or a publish, sends back what the page showed: the version,
and the hash the server gave with the text (WL-REQ-1925). The server refuses it with a 409 that
names what changed. The mutation reads the page again before it settles
(`readAgain`), the refusal says whether the page has the newest version since,
and `HttpError.changed` marks it. An accept of a spec takes the newest draft of
each of its rules along (WL-REQ-1296): its hash is of the text with those drafts,
and the page names them where it asks. A page that shows the text sets
`refetchOnWindowFocus: false` and `refetchOnReconnect: false` on its query, so the
text a reader accepts is the one they read. The document and rule pages also render
`ChangeNotice` (`src/components/ChangeNotice.tsx`), which reads the same thing again
every 30 seconds under a key of its own and offers Reload when it has changed
(WL-REQ-1997). The `mark` of `docPageRead` and `ruleRead` says what counts as a
change. A row about a text that is read elsewhere sends what it first showed, which
`src/hooks/use-as-read.ts` keeps. The pages of an idea and of a deliverable show
the thing itself and are read again under their reader, so they hold the decision
instead (`useSeenVersion`) until the reader says that they read the change.

Every decision on an approval goes through `decideApproval`
(`src/api/approvals.ts`), whatever it is about: a review, a deliverable, an impact
review, an idea's dossier. It takes the approval as the page showed it and sends
the hash of the decision that stood on it (`decision_sha256`). So nobody's
decision is replaced unless its next writer saw it, and a refusal says who
decided what, and why. Give a `TwoStepButton` that decides that hash in its
`subject` too, or hold the decision until the reader has read the other one.
An approval can also go while it is open on a page: withdrawn by hand, or not asked
for any more after somebody's answer. The refusal says so. It outlives the row like
any other, and the approval's own page stays to read (`isGone`).

A text that several people may write, an impact note, goes with the hash of the
one that stands above its form, or of none (`note_sha256`), so nobody replaces
words they have not seen. `Overtaken` says beside the form when somebody else's
came in, and what was typed stays. The answer to an impact review judges that
note, so it sends the same hash, and every place that takes the answer shows the
note. The viewer's own note, sent from the same page, counts as read. The task
form sends a changed title with the one its writer read (`asRead` of
`SchemaForm`). The mocks refuse an act that does not say what it is about
(`src/mocks/as-read.ts`).

Show a missing fact as missing. A panel with no data is left out or says so in
one line ("None."), and a page never makes up a count, a state or a record that
the server did not send.

A page that shows a body reads it with `?as=blocks&reading=true` and gives the
blocks to `src/editor/BodyView.tsx`. The server then links every reference and
sends the HTML of what the editor has no block for; those blocks are for
reading and must never be saved. `view-schema.ts` is what a reader sees of each
block: a heading's anchor is its `id`, and `BodyView` scrolls to the one in the
address. `diagrams.ts` draws mermaid blocks. `useBodyComments`
(`src/editor/use-body-comments.tsx`) gives a body its highlighted threads and
its comment panel. `src/pages/Rule.tsx` uses all of it.

A body that takes comments is a Tab stop with a frame, and `BodyKeys.tsx` gives
it a caret: the arrow keys move it, Shift selects, Enter goes to the comment
form. Bodies inside an element with `ONE_STOP` share one stop, and the caret goes
from each to the next. Any other `BodyView` is no stop: only its links are.

A document's page reads one answer, `GET /api/v1/docs/page` (`DocPage` in
`internal/model/docpage.go`): the text cut at its headings, each section with
its rule, its amendments and what is still a draft, and who may accept it.
`src/components/document/SectionList.tsx` shows the sections, a few at a time,
each in a `BodyView` of its own, so a spec of 60 rules stays quick to open.
`use-landing.ts` scrolls to the address's section while they arrive.

While rules of a spec have drafts, the page has three views, `?view=published`,
`drafts` and `changes` (WL-REQ-1924), and `revision` for an open candidate. The
server picks the one that opens and builds its text: `page.view` says which it
is, `page.drafts` lists the drafts and whether the reader may accept some.
`SpecDrafts.tsx` holds the notice and the accept (WL-REQ-1925), which sends each
draft's version and hash as read; a 409 names the rules that changed since.
Comments count into the stored text, so the views with other text take none.

A page that shows what changed between two versions uses
`src/components/view/BodyChanges.tsx` (WL-REQ-1912):

- `<BodyChanges before={blocks} after={blocks} />` shows one read-only body with
  added text green and underlined, and removed text red and struck through. Load
  both sides with `?as=blocks&reading=true`, from the rule or document, from
  `/versions/{n}`, or from `/docs/{id}` with `?body=candidate` for an open
  candidate or `?body=drafts` for a spec with its rules' drafts in place.
  Pass `before={null}` when the old text failed to load: the new text then shows
  with a notice, as it does when the comparison throws. It reads its props once,
  so give it a `key` that names both versions.
  A body with two or more headings starts with how many sections changed, a link
  to each, and a button that hides the rest. `rules` gives each rule's heading
  its `rule-<n>` id and a link to edit it.
- `<TextChange before={text} after={text} />` does the same for a heading or a
  title. Give `Page` a `tabTitle` beside it.
- `switchClass` and `choiceClass` (`src/components/view/switch.ts`) are the look
  of a switch between the texts of one page. It follows from `aria-current` on a
  link or `aria-pressed` on a button, so set that and nothing else.
- `<ChangesSwitch from={n} to={n} newer="Draft" />` switches between the changes
  and `?view=draft`, the newer text alone. Draw it when the newest version is
  not accepted and `last_accepted_version` is set. The page reads `view` itself.

`src/editor/body-diff.ts` makes the comparison and loads as its own chunk. It
pairs blocks by the words they share and compares a pair word by word, a table by
its rows and columns. It also cuts the result at its headings and says of each
section whether it changed; one that only got a new number does not count.

`src/components/approval/` holds the parts every page with approvals shares:
`ApprovalRow`, and `ApprovalDecision` for the decision itself. The server says in
each row's `decide` whether the viewer may take it and why not.

One page's own hooks go in `src/api/<feature>.ts` and its mocks in
`src/mocks/pages/<feature>.ts`, which `src/mocks/all.ts` picks up by itself: it
exports `handlers` and, when it keeps state, `reset`.

## Injected styles

The server's policy blocks a `<style>` element a library adds at run time unless
its hash is listed (WL-REQ-1304). `pnpm dev` sends no policy, so a blocked style
shows only on `lode-server`. `src/style-hashes.json` lists the hashes, and
`spaStyleHashes` in `internal/api/spa.go` carries the same list.
`src/style-hashes.test.tsx` fails when a library upgrade changes a hash: update
both.

## Data layer (`src/api/`, `src/mocks/`)

Every read goes through `src/api/`:

- `schema.d.ts`: generated from the server's OpenAPI document
  (`make web-gen`). Never edit it by hand.
- `client.ts`: `api`, the `openapi-fetch` client over that schema. Its
  middleware adds `X-Requested-With: lode-web` and a JSON content type to
  every write, which the server requires of a cookie-authorized write
  (WL-REQ-1770); the browser adds `Sec-Fetch-Site`. It names whom the page was
  loaded for in `X-Lode-Actor`, on reads as well, so make every request with
  `api`. `isForAnyone` lists the two that go without it. An `EventSource` sends
  no headers: let its events name what to read again, and read that with `api`.
- `queries.ts`: read hooks (`useMe`, `useProjects`, `useProjectCrew`, `useTasks`, `useProjectSummary`, ...).
- `mutations.ts`: write hooks (crew add/remove, lead handoff request/cancel, task create/update/delete), each invalidating the queries it changes. An error body is
  `ErrorResponse` (`{ "error": string }`); a hook throws it as an
  `HttpError` carrying the status.
- `list-mutations.ts`: optimistic create/update/delete over a `ListResource`
  (edit shows at once, rolls back on error and says so in the corner, refetch
  after the last overlapping write). Each resource in `mutations.ts` passes
  its own `send`/`remove` callbacks.
- `query-client.ts`: a failed read is retried once, never on a 4xx. A write is
  sent once, also when the browser says it is offline: it then fails at once.
- `types.ts`: re-exports of the generated shapes.

`queries.ts` covers only what the ported pages read: Projects, Crew, the
two Tasks pages (`/tasks` and a project's tasks, with a `due` date,
WL-REQ-1796, WL-REQ-1803), the Documents page (`src/pages/ProjectDocuments.tsx`:
`useProjectDocuments`, `useProjectDocs`, `useProjectRules` and the document
mutations, WL-REQ-1805) and the Overview, whose `ProjectSummary` card
(`src/components/ProjectSummary.tsx`, page in `src/pages/ProjectOverview.tsx`)
reads `GET /api/v1/projects/{id}/summary` through `useProjectSummary`
(WL-REQ-1797, WL-REQ-1804). The Overview's rally and focus
(`ProjectDirection`), agents (`AgentsAtWork`), decision rail (`DecisionRail`)
and the task list's Evidence column all read one request,
`GET /api/v1/projects/{id}/cockpit`, through `useProjectCockpit` in
`projectcockpit.ts` (WL-REQ-336). `queries.ts` also covers the Ideas pages (`useIdeas`, `useIdea` and
the idea mutations, WL-REQ-1806). An idea is private to its author until
`POST /api/v1/ideas/{id}/share` mints its design task in the
`LODE_INTAKE_PROJECT` project (WL-REQ-1799). The old `/work` routes are deleted, not
redirected. Every page of the design is ported
except its Home: `/` shows what the server's Home holds (WL-REQ-346), not the
design's meetings band. Page code from the
`worklode-design` prototype is written against `schema.d.ts`. That repo's
`docs/API.md` describes its mock API; the server's contract is
`GET /api/v1/openapi.json`.

### From an idea to a closed project

Four pages carry an idea to a published, closed project (WL-REQ-1609,
WL-REQ-1602, WL-REQ-1608, WL-REQ-1605). Their shared parts are in
`src/components/investigation/`.

- `/intake` (`src/pages/Intake.tsx`): every shared idea by where it stands.
- `/ideas/$ideaId/intake` (`src/pages/IdeaIntake.tsx`): one idea's dossier. It
  opens on `IntakeNext`, which says who acts next and holds the act itself.
- A project's Overview: `ProjectStages` over the page, and `ProjectPath`, the
  next step and the deliverables with their versions and sign-offs, beside the
  summary card. Both render for a story project only (`isInvestigation` in
  `src/lib/signoffs.ts`).
- `/projects/$projectId/crew`: the Crew and its deputy, invitations,
  contributors from outside (an invitation without an email) and the lead
  handoff.

Rules they share:

- An idea that an Editor or the Science Lead sends back stays where it is (step
  `refused`) until somebody who holds that role has it revised, parks it or
  closes it (`SentBackStep` in `IntakeNext`). Everybody else reads whose turn it
  is. `/intake` keeps these ideas in a group of their own.
- A sign-off always sends the revision that was on screen: the server takes none
  without it. The parts of a dossier are read per version (`version` in their
  query keys), so none of them can be older than the version being decided on.
- Someone who may not act sees why, and who can. `whoami` names the caller's
  groups for this; the server still decides.
- An act's hook is `useAct` (`src/api/intake.ts`): it refreshes the queries on
  success and on refusal. Forms are `ActForm`, which keeps what was typed.
  Its `onSubmit` returns the act's promise, so the form sends one act at a time
  and shows its refusal.
  Take the act with `perform`, which moves the focus once the page shows the
  new state: `mutate`'s `onSuccess` does not run when the act removes its form.
- A link somebody typed in is a `WebLink`, which opens a new tab, so nothing
  typed on the page is lost.
- Versions, stages, roles and events get their words in
  `src/lib/investigation.ts` and `src/lib/signoffs.ts`. The exact id stays
  beside them.
- What the server knows, a page does not guess: the publish gate says in which
  stage a deliverable's versions come in, whether they must be a commit, what
  has to be submitted or signed off before its first version
  (`submit_blocked`, WL-REQ-1994), and what changed when a sign-off opened
  again.
- Every version comes with an https link. Those from before that rule may have
  none, so a page shows the link only when there is one.
- A project's Deliverables page shows each deliverable's version and sign-offs
  under its name (`DeliverableStanding`), on an investigation only.
- A closed project offers no act. `useProjectClosed` (`src/api/stage.ts`) says
  so to a page that is not about the stages, such as the task list. What an
  investigation delivers is changed by its Crew or an administrator only:
  `usePlanLock` says whether the viewer may, and `PlanNote` why not.

MSW answers `/api/v1/*` with dummy data in `pnpm dev`
(`src/mocks/browser.ts`) and in tests (`src/mocks/node.ts`). `pnpm dev` shows
"Mock: viewing as", which signs in as another example person, so one developer
can walk an idea to a closed project: the mocks keep the server's rules and
its refusals (`src/mocks/candidates.ts`, `src/mocks/investigation.ts`). In a
test, `actAs` does the same and `seedExampleProject` adds the story project.
`src/mocks/handlers.ts` and `src/mocks/db.ts` type every mock body with
`Ok<path, method>` from `src/mocks/typed.ts`, so a mock shaped unlike the
Go type fails `pnpm typecheck` (WL-REQ-1309). `VITE_API_MOCKS=off` turns
MSW off and proxies `/api` to the Go server (see `.env.example`).

## Forms

A form keeps its values and field errors in React state (WL-REQ-1810);
`src/components/IdeaForm.tsx` is the example. A 422's `fields` arrive on
`HttpError.fields` and show under their fields (WL-REQ-1811).
`useLeaveGuard` (`src/hooks/use-leave-guard.ts`) and
`UnsavedChangesDialog` ask before leaving with unsaved changes
(WL-REQ-1812). `useDraft` (`src/hooks/use-draft.ts`) keeps the unsent
values in `localStorage` under `worklode:v1:draft:<actor>:<form>[:<id>]`;
every 401 deletes all of them (WL-REQ-1813). While its reader is signed out the
hook writes nothing: the values stay in the form, and are written again once the
same person is back. A page that loads deletes everybody else's drafts.

A form with more than a few fields, a `showWhen`, a `rows` field or a
`richtext` field is config-built (WL-REQ-1886): `src/forms/SchemaForm.tsx`
renders `src/forms/configs/<form>.json`. A config is registered in
`configs/index.ts` against its route's generated body (WL-REQ-1887).
`rules.ts` interprets the closed JSON Schema subset of WL-REQ-1888, with no
Ajv, and `configs.test.ts` checks every config. `widgets/` and `layouts/` hold
WL-REQ-1893's set. `IdeaForm` and `pages/EditTask.tsx` mount it. The page
reads the record from its own `GET` route. `field_access` on the record makes
a field text with its reason (WL-REQ-1890); `useDraft` compares the draft's
`base` with `updated_at` (WL-REQ-1891). A `richtext` field hosts `BodyEditor`
under the lock of the form's `lockKind` (WL-REQ-1892).

## Body editor

`src/editor/BodyEditor.tsx` edits a body as BlockNote
blocks and `BodyView.tsx` shows it read-only, with term marks (`[[Task|tasks]]`)
as links to the project's term pages (`term-marks.ts`, WL-REQ-1640). Typing
a mark marks the term. A backslash before a bracket (`\[[Task]]`) keeps it
literal and stays visible in the editor. `useBodyLock`
(`src/editor/use-body-lock.ts`) takes the lock, checks in, and reports a lost
lock, which `LockedDialog.tsx` explains (WL-REQ-1868). Saves send
`if_body_sha256` and `lock_session`; a 409 carries the stored text as
`body` and `blocks`. The routes are `/projects/$projectId/$kind/$n/edit`
(documents, and tasks through their form) and `/projects/$projectId/rule/$n/edit` (rules). The
MSW mocks keep lock state in `db.locks` (`src/mocks/db.ts`), served by the lock
handlers in `src/mocks/handlers.ts`.

The review page (`src/pages/Review.tsx`) has two bodies. A document or rule
review has no form: it reads the review and, when the latest round is focused,
the focused guide, and lists threads with `ThreadItem readOnly`. A change
review, over a task or a pull request, is `src/review/ChangeReview.tsx`: the
gate, the findings, the diff of each pull request, comments on its lines, and
the verdict (WL-REQ-1777). A project's Reviews page (`src/pages/ProjectReviews.tsx`)
lists what waits for a decision and every review of both kinds; the project
Documents page lists the open ones (`OpenReviews`).

In `src/review/`, `diff.ts` parses a unified diff and `change.ts` holds the
rules (which row a thread belongs on, whether a verdict covers the commits on
screen). Both are pure and tested alone. Three rules hold the page together:

- A verdict sends the commits on screen, never ones the reader has not seen.
  `ChangeReview` pins them. It asks for newer ones with `useNewer`, as
  `ChangeNotice` does, and offers the new version in place of the verdict when
  they move or when the server answers 409. A diff on screen is never replaced by
  another one while its commit stands.
- Every write goes through `useReviewWrite` in `src/api/changereview.ts`, which
  ignores a second tap while the first is on its way, holds the refusal
  (`useRefusal`), and reads the review when the answer is lost, to tell whether
  the write was recorded. Typed text lives in one `useDraft` until the server has
  it. `Unsent` shows what has no form on the page any more.
- A file body is one delegated click handler over plain rows in chunks with
  `content-visibility: auto`, so a diff of 5,000 lines stays smooth. Keep state
  and components out of the rows.

`src/mocks/changereview.ts` is the mock change, served by
`src/mocks/pages/changereview.ts`; its diffs are the files in
`src/mocks/fixtures/`.

A document or rule body shows its threads (WL-REQ-1317): `src/editor/threads.ts`
paints each open thread's byte range as a ProseMirror decoration, never a mark,
and maps a selection to the anchor's bytes and quote through `bytes.ts`
against the blocks as loaded. `CommentPanel.tsx` lists the threads and opens,
replies to and resolves them through the thread routes; the mocks keep them in
`db.threads`. A comment with words in it stays on the text it was started on,
whatever is selected since, until its writer moves it. A task body has none.

## DataTable: generic, schema-driven table component

`src/components/ui/data-table/` is a reusable table. Columns, sorting,
filtering, search and row actions come from a schema, not per-page code.
A consumer defines a `DataTableColumn[]` (field key, label, type:
`text`/`select`/`date`/`user`/`users`/`actions`/`custom`, plus `options`
for `select`) and renders `<DataTable columns={...} data={...} />`. See
`data-table/types.ts` for the full props.

- **Rows are controlled or uncontrolled.** Pass `onUpdateRow` /
  `onRemoveRow` / `onAddRow` and the table shows `data` as given and
  reports changes, which the page sends through a mutation. Leave them out
  and the table edits its own copy.
- **Row actions are per content type.** Each `RowAction` is declared by the
  consumer and gets `addRow` / `removeRow` / `updateRow` helpers. A
  "duplicate" action is `addRow` with a copy of the row. In uncontrolled
  mode, call only one helper per action (see the comment in `types.ts`).
- **View state can be page-owned.** `viewState` / `onViewStateChange` let
  the page own sort, filters and search, which is how they reach the URL.
- **Phones.** `stackOnPhones` shows each row as a block under the `md`
  breakpoint, every value behind its column's name, and the header as a
  strip of sort and filter buttons, so nothing scrolls sideways. Ideas,
  tasks and an idea's sources use it. Without it the table scrolls in its
  own box beside a pinned first column.
- **Column settings.** The toolbar's "Configure columns" button shows column
  pills (`column-settings.tsx`): drag to reorder (`@dnd-kit`, pointer,
  touch and keyboard), click the eye to hide. The actions column always
  stays last and visible. The layout is not saved yet; the spec saves it
  per user through `/api/me/preferences`.

## Page chrome: header, mobile menu

These toggle a class on `<html>`, and `src/index.css` does the rest, so
any element can react with a `:root.<class>` selector:

- `useHeaderScroll` (`src/hooks/use-header-scroll.ts`) sets `header-hidden`
  on scroll down and clears it on scroll up and on navigation.
- `useMobileMenu` (`src/hooks/use-mobile-menu.ts`) sets `mobile-menu-open`.
  The panel's roll-down, the staggered item fade-in and the icon swap are
  CSS keyed off it. It closes on Escape and on navigation.

**Sticky gotcha:** a `position: sticky` element needs its DOM parent to be
taller than itself. Wrapping it in a container sized to fit it (e.g. a
`<div className="hidden lg:block">`) leaves it nowhere to stick. Put
responsive visibility classes on the sticky element itself.

## Tests

`pnpm test` runs Vitest with jsdom. `src/test/setup.ts` starts MSW with
`onUnhandledRequest: "error"` and resets `db.ts` after each test.
`src/test/render.tsx` has `renderApp(path)` (the real router at a URL) and
`renderWithRouter(ui)` (one component in a throwaway router).

`make test-browser`, from the repo root, builds the app into the Go server and
drives both in a real browser (`e2e/browser_test.go`). CI's `webapp` job runs it
after the build.

## Known gaps / follow-ups

- See `FIGMA.md` for Figma-side gaps and the pages not yet ported.
