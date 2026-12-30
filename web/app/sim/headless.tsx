import { type Node as PMNode } from "prosemirror-model"
import { TextSelection } from "prosemirror-state"
import type { Blocks, BodyEditorInstance } from "@/editor/BodyEditor"
import { type Outcome, mount, check, server } from "./harness"
import { type Random, random } from "./random"

// The four measurements of baseline.mjs, in jsdom. Each edit goes in the way
// the app takes it: keys through ProseMirror's own handlers, styles and block
// types through the editor calls the toolbar makes.

interface Spot {
  node: PMNode
  /** Position of the text's first character */
  start: number
}

const isText = (n: PMNode) => n.isTextblock && n.type.name !== "codeBlock"

function spots(editor: BodyEditorInstance, want: (n: PMNode) => boolean = isText): Spot[] {
  const out: Spot[] = []
  editor.prosemirrorState.doc.descendants((node, pos) => {
    if (want(node)) out.push({ node, start: pos + 1 })
  })
  return out
}

function words(spot: Spot, trailingSpace: boolean): { from: number; to: number }[] {
  const text = spot.node.textBetween(0, spot.node.content.size, undefined, "\n")
  return [...text.matchAll(trailingSpace ? /[A-Za-z0-9]+ (?=\S)/g : /[A-Za-z0-9]+/g)].map((m) => ({
    from: spot.start + m.index,
    to: spot.start + m.index + m[0].length,
  }))
}

function select(editor: BodyEditorInstance, from: number, to = from) {
  const view = editor.prosemirrorView!
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)))
}

const KEY_CODES: Record<string, number> = { Tab: 9, Enter: 13, Backspace: 8, Delete: 46 }

function press(editor: BodyEditorInstance, key: string, shiftKey = false) {
  const view = editor.prosemirrorView!
  const event = new KeyboardEvent("keydown", { key, code: key, keyCode: KEY_CODES[key], shiftKey, bubbles: true, cancelable: true })
  view.dom.dispatchEvent(event)
  // A key nothing handled edits the page itself in a browser, which jsdom does not
  if (event.defaultPrevented || !["Backspace", "Delete"].includes(key)) return
  const { from, to, empty } = view.state.selection
  if (!empty) view.dispatch(view.state.tr.deleteSelection())
  else if (key === "Backspace") view.dispatch(view.state.tr.delete(from - 1, to))
  else view.dispatch(view.state.tr.delete(from, to + 1))
}

/** Typing, with the editor's own shortcuts (`**a**`, `- `) */
function type(editor: BodyEditorInstance, text: string) {
  for (const ch of text) {
    const view = editor.prosemirrorView!
    const { from, to } = view.state.selection
    const insert = () => view.state.tr.insertText(ch, from, to)
    if (!view.someProp("handleTextInput", (f) => f(view, from, to, ch, insert))) view.dispatch(insert())
  }
}

const SAMPLES = ["the server", "a (small) note", "x_y and *z*", "WL-7", "cost: $5", "50% done", "see [this]", "a < b", "end."]

const EDITS: Record<string, (e: BodyEditorInstance, r: Random) => boolean> = {
  "bold word and its space": (e, r) => styleWord(e, r, "bold", true),
  // A paragraph with a block above it at its own level, which is what Tab nests it under
  tab: (e, r) => {
    const list = spots(e, (n) => n.type.name === "paragraph" && n.childCount > 0).filter((s) => {
      const at = e.prosemirrorState.doc.resolve(s.start)
      return at.index(at.depth - 2) > 0
    })
    if (!list.length) return false
    select(e, r.pick(list).start)
    press(e, "Tab")
    return true
  },
  type: (e, r) => at(e, r, () => type(e, ` ${r.pick(SAMPLES)}`)),
  "delete a word": (e, r) => {
    const word = pickWord(e, r, false)
    if (!word) return false
    select(e, word.from, word.to)
    press(e, "Backspace")
    return true
  },
  "split a block": (e, r) => at(e, r, () => press(e, "Enter")),
  "join blocks": (e, r) => {
    select(e, r.pick(spots(e)).start)
    press(e, "Backspace")
    return true
  },
  "break a line": (e, r) => at(e, r, () => press(e, "Enter", true)),
  "bold a word": (e, r) => styleWord(e, r, "bold", false),
  "italic word": (e, r) => styleWord(e, r, "italic", false),
  "code word": (e, r) => styleWord(e, r, "code", false),
  link: (e, r) => {
    const word = pickWord(e, r, false)
    if (!word) return false
    select(e, word.from, word.to)
    e.createLink("https://example.com/a")
    return true
  },
  "change the block type": (e, r) => {
    const block = spots(e, (n) => n.isTextblock && isText(n))
    select(e, r.pick(block).start)
    const { block: now } = e.getTextCursorPosition()
    if (!Array.isArray(now.content)) return false // the toolbar's own rule
    const type = r.pick(["paragraph", "bulletListItem", "numberedListItem", "checkListItem", "quote", "heading"])
    e.updateBlock(now.id, { type, ...(type === "heading" ? { props: { level: r.pick([2, 3, 4]) } } : {}) } as never)
    return true
  },
}

const SPECIAL = ["bold word and its space", "tab"]
const PLAIN = Object.keys(EDITS).filter((k) => !SPECIAL.includes(k))

function at(e: BodyEditorInstance, r: Random, run: () => void): boolean {
  const spot = r.pick(spots(e))
  select(e, spot.start + r.below(spot.node.content.size + 1))
  run()
  return true
}

function pickWord(e: BodyEditorInstance, r: Random, trailingSpace: boolean) {
  const list = spots(e).flatMap((s) => words(s, trailingSpace))
  return list.length ? r.pick(list) : undefined
}

function styleWord(e: BodyEditorInstance, r: Random, style: "bold" | "italic" | "code", trailingSpace: boolean): boolean {
  const word = pickWord(e, r, trailingSpace)
  if (!word) return false
  select(e, word.from, word.to)
  e.toggleStyles({ [style]: true })
  return true
}

interface Measure {
  name: string
  earlier: string
  run: (e: BodyEditorInstance, r: Random) => boolean
}

const mixed = (kinds: string[]) => (e: BodyEditorInstance, r: Random) => {
  if (!spots(e).length) return false
  for (let done = 0, tries = 0; done < 10 && tries < 40; tries++) if (EDITS[r.pick(kinds)](e, r)) done++
  return true
}

const MEASURES: Measure[] = [
  { name: "style a word and the space after it", earlier: "592/598", run: (e, r) => styleWord(e, r, r.pick(["bold", "italic"] as const), true) },
  { name: "Tab on a text block", earlier: "245/319", run: EDITS.tab },
  { name: "ten mixed edits, those two among them", earlier: "413/680", run: mixed([...SPECIAL, ...PLAIN]) },
  { name: "ten mixed edits, without those two", earlier: "70/680", run: mixed(PLAIN) },
]

export interface Row {
  name: string
  earlier: string
  sessions: number
  wrong: number
  refused: number
  crashed: number
  /** The edits left the page as it was, as Tab does where nothing may nest */
  unchanged: number
  /** Text right, but a style, link, break or block differs */
  other: Record<string, number>
  examples: string[]
}

export async function measure(base: string, docs: { name: string; md: string; subject: string }[], seed: number): Promise<{ rows: Row[]; unopened: string[] }> {
  const h = await mount(document.body.appendChild(document.createElement("div")))
  const api = server(base)
  const opened: { name: string; subject: string; blocks: Blocks }[] = []
  const unopened: string[] = []
  for (const { name, md, subject } of docs) {
    const blocks = await api.load(md, subject)
    try {
      h.open(blocks)
      opened.push({ name, subject, blocks })
    } catch {
      unopened.push(name) // the editor throws on it, so nobody can edit it
    }
  }
  const rows: Row[] = []
  for (const [m, { name, earlier, run }] of MEASURES.entries()) {
    const row: Row = { name, earlier, sessions: 0, wrong: 0, refused: 0, crashed: 0, unchanged: 0, other: {}, examples: [] }
    for (const doc of opened) {
      h.open(doc.blocks)
      const opened = h.editor.prosemirrorState.doc
      let outcome: Outcome
      try {
        if (!run(h.editor, random(seed + hash(doc.name) + m * 104729))) continue
        if (h.editor.prosemirrorState.doc.eq(opened)) row.unchanged++
        outcome = await check(h, api, doc.subject)
      } catch (e) {
        row.crashed++
        row.sessions++
        if (row.examples.length < 60) row.examples.push(`${doc.name}: threw ${(e as Error).message}`)
        continue
      }
      row.sessions++
      const { wrong, refused } = outcome
      if (refused) row.refused++
      else if (wrong?.kind === "text") row.wrong++
      else if (wrong) row.other[wrong.kind] = (row.other[wrong.kind] ?? 0) + 1
      if ((wrong || refused) && row.examples.length < 60) row.examples.push(`${doc.name}: ${refused ? `refused: ${refused}` : `${wrong!.kind}\n    was ${wrong!.before}\n    now ${wrong!.after}`}`)
    }
    rows.push(row)
  }
  return { rows, unopened }
}

// A body draws the same edits whatever the other bodies are
const hash = (s: string) => [...s].reduce((h, c) => (Math.imul(h, 31) + c.charCodeAt(0)) >>> 0, 7)
