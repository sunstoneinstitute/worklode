import { afterEach, expect, test } from "vitest"
import type { Blocks } from "./BodyEditor"
import { type ComparedRule, createChangesEditor, shared } from "./body-diff"

type Block = Record<string, unknown>
const run = (text: string, styles = {}) => ({ type: "text", text, styles })
const runs = (content: string | unknown[]) => (typeof content === "string" ? [run(content)] : content)
const block = (type: string, content: string | unknown[], props = {}, children: Block[] = []): Block => ({ type, props, content: runs(content), children })
const p = (content: string | unknown[]) => block("paragraph", content)
const li = (text: string, children: Block[] = []) => block("bulletListItem", text, {}, children)
const nr = (text: string, props = {}) => block("numberedListItem", text, props)
const source = (markdown: string, html = `<p>${markdown}</p>`): Block => ({ type: "source", props: { markdown, html } })
const table = (...rows: string[][]): Block => ({
  type: "table",
  content: { type: "tableContent", headerRows: 1, rows: rows.map((cells) => ({ cells: cells.map((c) => [run(c)]) })) },
})

const mounted: (() => void)[] = []
afterEach(() => mounted.splice(0).forEach((stop) => stop()))

function show(before: Block[], after: Block[], rules?: ComparedRule[]) {
  const { editor, same, sections } = createChangesEditor(before as Blocks, after as Blocks, rules)
  const host = document.createElement("div")
  document.body.append(host)
  editor.mount(host)
  mounted.push(() => {
    editor.unmount()
    host.remove()
  })
  return { root: editor.domElement!, same, sections }
}

/** The text of a changed body: [-removed-], {+added+}, ~restyled~, a line per block */
function read(root: Element): string[] {
  const text = (node: Node): string => {
    if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? ""
    const el = node as HTMLElement
    const inner = [...el.childNodes].map(text).join(["TR"].includes(el.tagName) ? " | " : "")
    if (!inner.trim() && el.tagName !== "TD") return inner
    if (el.tagName === "DEL") return `[-${inner}-]`
    if (el.tagName === "INS") return `{+${inner}+}`
    if (el.classList.contains("bn-changed")) return `~${inner}~(${el.dataset.note})`
    return inner
  }
  const lines: string[] = []
  for (const content of root.querySelectorAll<HTMLElement>(".bn-block-content")) {
    const wrap = content.parentElement!.closest("ins, del, .bn-changed")
    const kind = wrap ? { INS: "+", DEL: "-", SPAN: `(${(wrap as HTMLElement).dataset.note})` }[wrap.tagName] : " "
    const body = content.dataset.contentType === "table" ? [...content.querySelectorAll("tr")].map(text) : [text(content)]
    lines.push(...body.map((line) => `${kind} ${line}`.trimEnd()))
  }
  return lines
}
const diff = (before: Block[], after: Block[]) => read(show(before, after).root)

test("a list item drawn as HTML is compared as an item, and keeps its number and its neighbours'", () => {
  const html = (n: number, text: string) => source(`${n}. ${text}`, `<ol start="${n}"><li>${text}</li></ol>`)
  const numbers = (root: HTMLElement) => [...root.querySelectorAll(".bn-block-content")].map((el) => el.getAttribute("data-number") ?? el.querySelector("ol")?.getAttribute("start"))
  const before = [nr("Rinse the beaker"), html(2, "Press <kbd>Start</kbd> and wait a minute"), nr("Dry the beaker", { start: 3 })]
  const { root } = show(before, [nr("Rinse the beaker"), nr("Fill the beaker"), html(3, "Press <kbd>Start</kbd> and wait an hour"), nr("Dry the beaker", { start: 4 })])
  expect(read(root)).toEqual(["  Rinse the beaker", "+ Fill the beaker", "  Press Start and wait [-a minute-]{+an hour+}", "  Dry the beaker"])
  expect(numbers(root)).toEqual(["1", "2", "3", "4"])
  // An item that only got another number did not change
  const moved = show(before, [nr("Put on gloves"), nr("Rinse the beaker"), html(3, "Press <kbd>Start</kbd> and wait a minute"), nr("Dry the beaker", { start: 4 })])
  expect(read(moved.root)).toEqual(["+ Put on gloves", "  Rinse the beaker", "  Press Start and wait a minute", "  Dry the beaker"])
  expect(numbers(moved.root)).toEqual(["1", "2", "3", "4"])
})

test("a change that words cannot show stands as the old one and the new one, drawn", () => {
  const html = (tag: string) => source(`Press <${tag}>Start</${tag}>`, `<p>Press <${tag}>Start</${tag}></p>`)
  const { root, same } = show([html("kbd")], [html("samp")])
  expect(read(root)).toEqual(["- Press Start", "+ Press Start"])
  expect(root.querySelector("del kbd, ins samp")).toBeInTheDocument()
  expect(same).toBe(false)
})

test("marks whole words, and a rewording around a small word as one change", () => {
  expect(diff([p("Every sample goes through a blank first.")], [p("Each sample goes through a second blank first.")])).toEqual([
    "  [-Every-]{+Each+} sample goes through a{+ second+} blank first.",
  ])
  expect(diff([p("See WL-REQ-12 and don't stop at 0.5 m.")], [p("See WL-REQ-13 and don't stop at 0.7 m.")])).toEqual([
    "  See [-WL-REQ-12-]{+WL-REQ-13+} and don't stop at [-0.5-]{+0.7+} m.",
  ])
  expect(diff([p("The boat leaves the pier at nine every day.")], [p("Each boat carries the crew at nine every day.")])).toEqual([
    "  [-The-]{+Each+} boat [-leaves the pier-]{+carries the crew+} at nine every day.",
  ])
})

test("an added paragraph leaves the ones around it alone", () => {
  expect(
    diff(
      [p("The station lead checks every jar before the boat leaves the pier."), p("A jar without a label is thrown away."), p("The log is signed.")],
      [
        p("Each boat carries two spare meshes, sealed in glass."),
        p("The station lead checks every jar twice before the boat leaves."),
        p("A jar without a label is set aside."),
        p("The log is signed."),
      ],
    ),
  ).toEqual([
    "+ Each boat carries two spare meshes, sealed in glass.",
    "  The station lead checks every jar {+twice +}before the boat leaves[- the pier-].",
    "  A jar without a label is [-thrown away-]{+set aside+}.",
    "  The log is signed.",
  ])
})

test("a removed paragraph stands before what replaced it", () => {
  expect(diff([p("Alpha one."), p("Entirely gone now.")], [p("Alpha one."), p("Something new here.")])).toEqual([
    "  Alpha one.",
    "- Entirely gone now.",
    "+ Something new here.",
  ])
})

test("lists compare item by item, nested ones too", () => {
  expect(diff([li("One"), li("Two", [li("Two a"), li("Gone")]), li("Three")], [li("One"), li("Two", [li("Two a"), li("Added")]), li("Three more")])).toEqual([
    "  One",
    "  Two",
    "  Two a",
    "- Gone",
    "+ Added",
    "  Three{+ more+}",
  ])
})

test("numbered items keep the numbers of their own version", () => {
  const { root } = show([nr("Rinse the net"), nr("Seal the jar"), nr("Sign the log")], [nr("Rinse the net"), nr("Weigh it"), nr("Dry it"), nr("Sign the log")])
  const numbers = [...root.querySelectorAll<HTMLElement>("[data-number]")].map((el) => `${el.dataset.number} ${el.textContent}`)
  expect(numbers).toEqual(["1 Rinse the net", "2 Seal the jar", "2 Weigh it", "3 Dry it", "4 Sign the log"])
})

test("tables compare by row and column, and keep their shape", () => {
  const before = table(["Station", "Volume"], ["Basel", "40"], ["Cologne", "55"], ["Mainz", "12"])
  expect(diff([before], [table(["Station", "Volume"], ["Basel", "42"], ["Cologne", "55"], ["Rotterdam", "60"])])).toEqual([
    "  Station | Volume",
    "  Basel | [-40-]{+42+}",
    "  Cologne | 55",
    "  [-Mainz-] | [-12-]",
    "  {+Rotterdam+} | {+60+}",
  ])
  const { root } = show([before], [table(["Station", "Depth", "Volume"], ["Basel", "1 m", "40"], ["Cologne", "2 m", "55"])])
  expect(read(root)).toEqual(["  Station | {+Depth+} | Volume", "  Basel | {+1 m+} | 40", "  Cologne | {+2 m+} | 55", "  [-Mainz-] |  | [-12-]"])
  // Nothing may stand between a table, its rows and its cells
  expect(root.querySelector("ins tr, del tr, ins td, del td, ins th, del th")).toBeNull()
})

test("code compares line by line and stays code", () => {
  const code = (text: string, language = "python") => block("codeBlock", text, { language })
  expect(diff([code("def f(a):\n    return a\n")], [code("def f(a, b):\n    return a - b\n")])).toEqual(["  def f(a{+, b+}):\n    return a{+ - b+}"])
  expect(diff([code("x = 1", "python")], [code("x = 1", "r")])).toEqual(["(Language was python) x = 1"])
})

test("says what a block was when its words stayed", () => {
  const cases: [Block, Block, string][] = [
    [block("heading", "Steps", { level: 2 }), block("heading", "Steps", { level: 3 }), "Was a level 2 heading"],
    [block("checkListItem", "Label", { checked: false }), block("checkListItem", "Label", { checked: true }), "Was not ticked"],
    [block("callout", "Mind it", { kind: "warning" }), block("callout", "Mind it", { kind: "tip" }), "Was marked warning"],
  ]
  for (const [before, after, note] of cases) expect(diff([before], [after])[0]).toContain(`(${note})`)
})

test("a restyled word is marked, a moved anchor is not", () => {
  expect(diff([p("Dry it well now")], [p([run("Dry it "), run("well", { bold: true }), run(" now")])])).toEqual(["  Dry it ~well~(Formatting changed) now"])
  const link = (href: string) => ({ type: "link", href, content: [run("the rule")] })
  expect(diff([p([run("See "), link("/rules/A-1")])], [p([run("See "), link("/rules/A-2")])])).toEqual(["  See ~the rule~(Link changed)"])
  const moved = show([block("heading", "Steps", { level: 2, anchor: "sec-1" })], [block("heading", "Steps", { level: 2, anchor: "sec-2" })])
  expect(moved.same).toBe(true)
})

test("Markdown with no block of its own is compared as it is written", () => {
  // As the page shows it, not as it is written
  expect(diff([source("<b>Dry at 60 degrees</b>")], [source("<b>Dry at 40 degrees</b>")])).toEqual(["  Dry at [-60-]{+40+} degrees"])
  expect(
    diff(
      [source("<details>1", "<details><summary>Why?</summary><p>Salt dries slowly.</p></details>")],
      [source("<details>1 2", "<details><summary>Why?</summary><p>Salt dries slowly.</p><p>Ask the lab.</p></details>")],
    ),
  ).toEqual(["  Why?", "  Salt dries slowly.", "+ Ask the lab."])
  // What is left out of the page shows as it is written there too
  expect(diff([source("<!-- dry at 60 -->", "")], [source("<!-- dry at 40 -->", "")])).toEqual(["  <!-- dry at [-60-]{+40+} -->"])
  expect(diff([source("one thing")], [source("another matter")])).toEqual(["- one thing", "+ another matter"])
})

test("a table the editor cannot edit compares by its cells", () => {
  const aligned = (volume: number) =>
    source(`| A | V |\n|---|--:|\n| Basel | ${volume} |`, `<table><thead><tr><th>A</th><th>V</th></tr></thead><tbody><tr><td><a href="/r">Basel</a></td><td>${volume}</td></tr></tbody></table>\n`)
  const { root } = show([aligned(40)], [aligned(42)])
  expect(read(root)).toEqual(["  A | V", "  Basel | [-40-]{+42+}"])
  expect(root.querySelector("a")).toHaveAttribute("href", "/r")
})

const every: [string, Block][] = [
  ["paragraph", p("Words")],
  ["heading", block("heading", "Words", { level: 2 })],
  ["bulletListItem", li("Words")],
  ["numberedListItem", nr("Words")],
  ["checkListItem", block("checkListItem", "Words", { checked: true })],
  ["table", table(["Words"], ["More"])],
  ["codeBlock", block("codeBlock", "Words", { language: "go" })],
  ["quote", block("quote", "Words")],
  ["callout", block("callout", "Words", { kind: "tip" })],
  ["image", { type: "image", props: { url: "https://example.com/a.png", caption: "Words" } }],
  ["source", source("Words")],
]
test.each(every)("marks an added and a removed %s whole", (type, made) => {
  const kept = p("Kept text")
  const added = show([kept], [kept, made]).root
  const removed = show([made, kept], [kept]).root
  expect(added.querySelectorAll(`ins.bn-inserted-block [data-content-type="${type}"]`)).toHaveLength(1)
  expect(removed.querySelectorAll(`del.bn-deleted-block [data-content-type="${type}"]`)).toHaveLength(1)
  expect(added.querySelectorAll("del")).toHaveLength(0)
  expect(removed.querySelectorAll("ins")).toHaveLength(0)
})

test("the same body has no marks, and an emptied one is all removed", () => {
  const body = [p("Same"), li("One", [li("Two")]), table(["A"], ["B"]), source("x")]
  const { root, same } = show(body, body)
  expect(same).toBe(true)
  expect(root.querySelector("ins, del, .bn-changed")).toBeNull()
  expect(diff([p("Gone")], [])).toEqual(["- Gone"])
  expect(diff([], [p("New")])).toEqual(["+ New"])
  expect(show([], []).same).toBe(true)
})

const h = (text: string, anchor = "", level = 2) => block("heading", text, { level, anchor })
const changes = (before: Block[], after: Block[]) => show(before, after).sections.map(({ id, heading, change }) => [id, heading, change ?? "same"].join("|"))

test("says of each section whether it changed, and only its number moved", () => {
  const title = h("Sampling", "", 1)
  const before = [title, p("Why we sample."), h("1. Scope", "sec-1"), p("The river."), h("2. Blanks", "sec-2"), p("One per day."), h("2.1 Jars", "sec-2.1", 3), p("Glass."), h("3. Notes", "sec-3"), p("None.")]
  const after = [title, p("Why we sample."), h("1. Scope", "sec-1"), p("The river."), h("2. Weather", "sec-2"), p("Every hour."), h("3. Blanks", "sec-3"), p("Two per day."), h("3.1 Jars", "sec-3.1", 3), p("Glass.")]
  expect(changes(before, after)).toEqual([
    "||same",
    "sec-1|1. Scope|same",
    "sec-2|2. Weather|added",
    "sec-3|3. Blanks|changed",
    "sec-3.1|3.1 Jars|number",
    // Another section has its anchor now
    "heading-10|3. Notes|removed",
  ])
  const { root } = show(before, after)
  expect(root.querySelectorAll("#sec-3")).toHaveLength(1)
  const kept = [...root.querySelectorAll(".bn-block-outer")].filter((el) => !el.matches(".bn-unchanged")).map((el) => el.textContent)
  expect(kept).toEqual(["2. Weather", "Every hour.", "23. Blanks", "OneTwo per day.", "3. Notes", "None."])
})

test("a section with a new heading over the same text is one that changed", () => {
  expect(changes([h("Blanks"), p("One per day.")], [h("Empty jars"), p("One per day.")])).toEqual(["heading-1|Empty jars|changed"])
  expect(changes([h("Blanks"), p("One per day.")], [h("Weather"), p("Hourly wind speed")])).toEqual(["heading-0|Blanks|removed", "heading-2|Weather|added"])
})

test("each rule's heading has the rule's id and a link to edit it, wherever the change put it", () => {
  const rules = [1, 2, 3, 12].map((n) => ({ ref: `WL-REQ-${n}`, id: `rule-${n}`, edit: `/rule/${n}/edit` }))
  const { root } = show(
    [h("1. Scope (WL-REQ-1)", "sec-1"), p("The river."), h("2. Jars (WL-REQ-2)", "sec-2"), p("Glass."), h("3. Notes (WL-REQ-3)", "sec-3"), p("None."), h("4. Maps", "sec-4")],
    [h("1. Weather", "sec-1"), p("Every hour."), h("2. Scope (WL-REQ-1)", "sec-2"), p("The river."), h("3. Glass jars (WL-REQ-2)", "sec-3"), p("Glass."), h("4. Maps", "sec-4")],
    rules,
  )
  const at = [...root.querySelectorAll('[id^="rule-"]')].map((el) => [el.id, el.querySelector("h2")!.id, el.querySelector("a")?.getAttribute("href")])
  expect(at).toEqual([
    ["rule-1", "sec-2", "/rule/1/edit"],
    ["rule-2", "sec-3", "/rule/2/edit"],
    // Removed, so there is nothing to edit here
    ["rule-3", expect.stringMatching(/^heading-/), undefined],
  ])
  expect(root.querySelector("#rule-1 a")).toHaveAccessibleName("Edit WL-REQ-1")
})

test("two long, unrelated texts finish", () => {
  const words = (seed: number) => Array.from({ length: 4000 }, (_, i) => `w${(i * seed) % 7919}`).join(" ")
  const many = (seed: number) => Array.from({ length: 700 }, (_, i) => p(`Item ${i} ${(i * seed) % 97}`))
  const start = performance.now()
  show([block("codeBlock", words(31))], [block("codeBlock", words(37))])
  show(many(3), many(5))
  expect(performance.now() - start).toBeLessThan(20_000)
})

test("finds the longest shared run of items", () => {
  const text = (s: string) => [...s]
  const kept = (a: string, b: string) => shared(text(a), text(b)).map(([i, j]) => (expect(a[i]).toBe(b[j]), a[i])).join("")
  expect(kept("abcabba", "cbabac")).toHaveLength(4)
  expect(kept("", "abc")).toBe("")
  expect(kept("xaby", "xby")).toBe("xby")
  expect(kept("kitten", "sitting")).toBe("ittn")
})
