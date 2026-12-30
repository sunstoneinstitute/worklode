import type { Node as PMNode } from "prosemirror-model"
import type { EditorView } from "prosemirror-view"
import type { BodyEditorInstance } from "@/editor/BodyEditor"
import type { Random } from "./random"
import { html, markdown, plain, typed } from "./text"

// What a simulated person does. An action is a generator: it yields batches of
// real browser input, which browser.mjs sends through the DevTools protocol,
// and looks at the page in between. Everything random comes from `r`, so an
// action does the same thing in the same document.

/** Modifier bits of the DevTools protocol */
export const ALT = 1
export const CTRL = 2
export const SHIFT = 8

export type Input =
  | { key: string; mods?: number }
  | { type: string }
  | { click: [x: number, y: number]; mods?: number; count?: number }
  | { move: [x: number, y: number] }
  | { drag: [x: number, y: number, toX: number, toY: number]; native?: boolean }
  /** The steps of an input method's composition; the last one is committed */
  | { compose: string[] }

export interface Context {
  editor: BodyEditorInstance
  view: EditorView
  r: Random
  /** Says what the action did, for a person reading a failure */
  say: (what: string) => void
}

export class Missed extends Error {}
/** Characters that went in and did not show up */
export class Swallowed extends Error {}

type Step = AsyncGenerator<Input[], void, void>

const isWritable = (n: PMNode) => n.isTextblock
const isInline = (n: PMNode) => n.isTextblock && n.type.name !== "codeBlock"

interface Spot {
  node: PMNode
  start: number
}

function spots(c: Context, want: (n: PMNode) => boolean = isWritable): Spot[] {
  const out: Spot[] = []
  c.view.state.doc.descendants((node, pos) => {
    if (want(node)) out.push({ node, start: pos + 1 })
    return !node.isTextblock
  })
  return out
}

function spot(c: Context, want?: (n: PMNode) => boolean): Spot {
  const list = spots(c, want)
  if (!list.length) throw new Missed("no such block")
  return c.r.pick(list)
}

const show = (s: string) => JSON.stringify(s.length > 80 ? `${s.slice(0, 77)}…` : s)
const letters = (s: string) => (s.match(/[^\s\u200b\ufeff]/gu) ?? []).length
function lettersIn(c: Context) {
  let sum = letters(c.view.state.doc.textContent)
  // An image's description is shown under it
  c.view.state.doc.descendants((n) => {
    if (n.type.name === "image") sum += letters(n.attrs.caption)
  })
  return sum
}
// Selected table cells are a range each
const selected = (c: Context) => c.view.state.selection.ranges.map(({ $from, $to }) => c.view.state.doc.textBetween($from.pos, $to.pos, "\n", "\n")).join("\n")

/** Waits for something the page shows a moment later */
async function until<T>(find: () => T | null | undefined | false, ms = 300): Promise<T> {
  for (let waited = 0; ; waited += 4) {
    const found = find()
    if (found) return found
    if (waited > ms) throw new Missed("did not appear")
    await new Promise((resolve) => setTimeout(resolve, 4))
  }
}

const isShown = (el: Element | null | undefined): el is HTMLElement => {
  const box = el?.getBoundingClientRect()
  return !!box && box.width > 0 && box.height > 0
}

const byLabel = (label: string) => document.querySelector(`button[aria-label="${label}"]:not([disabled])`)

function middle(el: Element): [number, number] {
  let box = el.getBoundingClientRect()
  if (box.top < 0 || box.bottom > innerHeight) {
    el.scrollIntoView({ block: "center", behavior: "instant" })
    box = el.getBoundingClientRect()
  }
  return [box.left + box.width / 2, box.top + box.height / 2]
}

const click = (el: Element): Input => ({ click: middle(el) })

function pointAt(c: Context, pos: number): [number, number] {
  let at = c.view.coordsAtPos(pos)
  if (at.top < 80 || at.bottom > innerHeight - 40) {
    const { node } = c.view.domAtPos(pos)
    ;(node instanceof Element ? node : node.parentElement)?.scrollIntoView({ block: "center", behavior: "instant" })
    scrollBy(0, c.view.coordsAtPos(pos).top - innerHeight / 2)
    at = c.view.coordsAtPos(pos)
  }
  return [at.left, (at.top + at.bottom) / 2]
}

/** A point in the text, once no menu or toolbar lies over it: a person sees one, and moves it out of the way */
async function* clear(c: Context, pos: number): AsyncGenerator<Input[], [number, number], void> {
  const free = () => {
    const at = pointAt(c, pos)
    for (const x of [at[0], at[0] + 2]) if (c.view.dom.contains(document.elementFromPoint(x, at[1]))) return [x, at[1]] as [number, number]
    return null
  }
  // The arrow drops a selection, whose toolbar can lie over the text
  for (const input of [null, { move: pointAt(c, pos) }, { key: "ArrowRight" }, { key: "Escape" }]) {
    if (input) yield [input]
    const at = free()
    if (at) return at
  }
  throw new Missed("covered")
}

/** Clicks in the text. An open list takes the first click to close, so a person clicks again */
async function* clickAt(c: Context, pos: number): Step {
  for (let i = 0; i < 2; i++) {
    yield [{ click: yield* clear(c, pos) }]
    if (await until(() => c.view.hasFocus(), 60).catch(() => false)) return
  }
  throw new Missed("the click did not reach the text")
}

async function* caret(c: Context, s: Spot, offset = c.r.below(s.node.content.size + 1)): Step {
  yield* clickAt(c, s.start + offset)
  // Hands take longer than the editor to get from the click to the first key
  await until(() => c.view.state.selection.empty && Math.abs(c.view.state.selection.from - s.start - offset) < 2, 250).catch(() => null)
  c.say(`click ${s.node.type.name} ${show(s.node.textContent)} at ${offset}`)
}

async function* range(c: Context, from: number, to: number): Step {
  yield* clickAt(c, from)
  // Shift extends from the caret, so it has to have moved, as it has for a person
  await until(() => c.view.state.selection.empty && Math.abs(c.view.state.selection.from - from) < 2, 60).catch(() => c.say(`the caret is at ${c.view.state.selection.from}, not ${from}`))
  yield [{ click: yield* clear(c, to), mods: SHIFT }]
  if (from !== to) await until(() => !c.view.state.selection.empty, 250).catch(() => null)
  c.say(`select ${show(selected(c))}`)
}

/** Where typing goes now */
const where = (c: Context) => {
  const el = document.activeElement
  const { $from, empty } = c.view.state.selection
  return `focus is in ${el === c.view.dom ? "the editor" : `${el?.tagName} ${el?.getAttribute("aria-label") ?? el?.className ?? ""}`}, ${empty ? "caret" : "selection"} in ${$from.parent.type.name} ${show($from.parent.textContent)} at ${$from.parentOffset}`
}

/** `rules`: how many ruled lines are in it, which a table cell shows as `---`. Runs input that adds `text`'s letters and nothing else, in place of what is selected */
async function* adds(c: Context, text: string, input: Input[], rules = 0): Step {
  // The editor turns an entity, a shortcode or an anchor into what it stands
  // for, where the person sees it: at once, or when the cursor leaves the block
  const { $from, $to } = c.view.state.selection
  const before = $from.parent.textBetween(0, $from.parentOffset, undefined, "\n")
  const after = $to.parent.textBetween($to.parentOffset, $to.parent.content.size, undefined, "\n")
  // Half typed, the text can meet what follows it: `&` before `ne;`
  for (let i = 1; i <= text.length; i++) if (/&#?\w+;|:[\w+-]+:|\{#/.test(before + text.slice(0, i) + after)) return yield input
  const want = lettersIn(c) - letters(selected(c)) + letters(text)
  yield input
  // Text after a pair of marks that lay there unread, as `__init__`, can turn it into a style, without the marks
  const pair = /(?<![\p{L}\p{N}])(\*\*|\*|__|_|~~|`)(?!\s)[^*_~`]+\1$/u.exec(before)?.[1].length ?? 0
  const isAll = () => [want, want + 3 * rules, want - 2 * pair].includes(lettersIn(c))
  if (!isAll()) {
    await new Promise((resolve) => setTimeout(resolve, 20))
    if (!isAll()) throw new Swallowed(`${show(text)} went in, and the page holds ${lettersIn(c)} characters where ${want} were expected; ${where(c)}`)
  }
}

async function* write(c: Context, sample: { text: string; literal: boolean }): Step {
  c.say(`type ${show(sample.text)}`)
  if (sample.literal) yield* adds(c, sample.text, [{ type: sample.text }])
  else yield [{ type: sample.text }]
}

/** A word, with what stands around it: the shapes a person's selection takes */
function wordRange(c: Context): [number, number, string] {
  const s = spot(c, (n) => isInline(n) && /[\p{L}\p{N}]/u.test(n.textContent))
  const text = s.node.textBetween(0, s.node.content.size, undefined, "\n")
  const words = [...text.matchAll(/[\p{L}\p{N}]+/gu)]
  const word = c.r.pick(words)
  let from = word.index
  let to = from + word[0].length
  const shape = c.r.weighted({ word: 4, "word and the space after": 3, "space before and word": 1, "part of a word": 2, "several words": 3, "word and punctuation": 2 })
  if (shape === "word and the space after" && text[to] === " ") to++
  else if (shape === "space before and word" && text[from - 1] === " ") from--
  else if (shape === "part of a word" && to - from > 1) {
    from += c.r.below(to - from - 1)
    to = from + 1 + c.r.below(to - from - 1)
  } else if (shape === "several words") {
    const last = words[Math.min(words.indexOf(word) + 1 + c.r.below(4), words.length - 1)]
    to = last.index + last[0].length
  } else if (shape === "word and punctuation") {
    while (/[^\p{L}\p{N}\s]/u.test(text[to] ?? "")) to++
    if (/[^\p{L}\p{N}\s]/u.test(text[from - 1] ?? "")) from--
  }
  return [s.start + from, s.start + to, shape]
}

const STYLE_KEYS = [
  ["Ctrl+B", { key: "b", mods: CTRL }],
  ["Ctrl+I", { key: "i", mods: CTRL }],
  ["Ctrl+E", { key: "e", mods: CTRL }],
  ["Ctrl+U", { key: "u", mods: CTRL }],
  ["Ctrl+Shift+S", { key: "S", mods: CTRL | SHIFT }],
] as const

const TOOLBAR_STYLES = ["Bold", "Italic", "Strikethrough", "Inline code"]
const TOOLBAR_BLOCKS = ["Bullet list", "Numbered list", "Task list", "Quote", "Code block", "Callout"]

/** Puts something on the real clipboard, as another program would */
function fillClipboard(data: Record<string, string>) {
  const fill = (event: ClipboardEvent) => {
    event.preventDefault()
    event.stopImmediatePropagation()
    for (const [type, value] of Object.entries(data)) event.clipboardData!.setData(type, value)
  }
  addEventListener("copy", fill, { capture: true })
  document.execCommand("copy")
  removeEventListener("copy", fill, { capture: true })
}

/** The plain text a browser puts beside HTML on the clipboard */
function textOf(source: string) {
  const el = document.body.appendChild(document.createElement("div"))
  el.append(...new DOMParser().parseFromString(source, "text/html").body.childNodes)
  for (const details of el.querySelectorAll("details")) details.open = true
  const text = el.innerText
  el.remove()
  return text
}

async function* menuItem(c: Context, names?: RegExp): Step {
  const items = await until(() => {
    const list = [...document.querySelectorAll('[role="menuitem"], [role="menuitemcheckbox"]')].filter((el) => isShown(el) && (!names || names.test(el.textContent)))
    return list.length ? list : null
  })
  const item = c.r.pick(items)
  c.say(`choose ${show(item.textContent)}`)
  yield [click(item)]
}

async function* hoverBlock(c: Context): AsyncGenerator<Input[], HTMLElement, void> {
  const s = spot(c)
  const [x, y] = pointAt(c, s.start)
  yield [{ move: [x + 1, y] }, { move: [x + 4, y] }]
  const handle = await until(() => {
    const el = document.querySelector('.bn-side-menu [draggable="true"]')
    return isShown(el) ? el : null
  })
  c.say(`point at ${s.node.type.name} ${show(s.node.textContent)}`)
  return handle
}

async function* hoverCell(c: Context): AsyncGenerator<Input[], void, void> {
  const cells = [...c.view.dom.querySelectorAll("td, th")]
  if (!cells.length) throw new Missed("no table")
  const [x, y] = middle(c.r.pick(cells))
  yield [{ move: [x - 2, y] }, { move: [x, y] }]
}

export const ACTIONS: Record<string, (c: Context) => Step> = {
  async *"type text"(c) {
    yield* caret(c, spot(c))
    yield* write(c, plain(c.r))
  },
  async *"type at the end of a block"(c) {
    const s = spot(c)
    yield* caret(c, s, s.node.content.size)
    yield* write(c, plain(c.r))
  },
  async *"type Markdown"(c) {
    yield* caret(c, spot(c))
    yield* write(c, typed(c.r))
  },
  async *"new block"(c) {
    const s = spot(c, isInline)
    yield* caret(c, s, s.node.content.size)
    c.say("press Enter")
    yield [{ key: "Enter" }]
    yield* write(c, c.r.chance(0.5) ? typed(c.r) : plain(c.r))
  },
  async *Enter(c) {
    yield* caret(c, spot(c))
    const times = c.r.weighted({ 1: 5, 2: 2, 3: 1 })
    c.say(`press Enter, ${times} times`)
    yield Array.from({ length: Number(times) }, () => ({ key: "Enter" }))
    if (c.r.chance(0.6)) yield* write(c, plain(c.r))
  },
  async *"Shift+Enter"(c) {
    yield* caret(c, spot(c))
    c.say("press Shift+Enter")
    yield [{ key: "Enter", mods: SHIFT }]
    if (c.r.chance(0.5)) yield* write(c, plain(c.r))
  },
  async *Backspace(c) {
    const s = spot(c)
    yield* caret(c, s, c.r.chance(0.6) ? 0 : undefined)
    const mods = c.r.chance(0.2) ? CTRL : 0
    const times = 1 + c.r.below(3)
    c.say(`press ${mods ? "Ctrl+" : ""}Backspace, ${times} times`)
    yield Array.from({ length: times }, () => ({ key: "Backspace", mods }))
  },
  async *Delete(c) {
    const s = spot(c)
    yield* caret(c, s, c.r.chance(0.6) ? s.node.content.size : undefined)
    const times = 1 + c.r.below(3)
    c.say(`press Delete, ${times} times`)
    yield Array.from({ length: times }, () => ({ key: "Delete" }))
  },
  async *Tab(c) {
    yield* caret(c, spot(c))
    c.say("press Tab")
    yield [{ key: "Tab" }]
  },
  async *"Shift+Tab"(c) {
    yield* caret(c, spot(c))
    c.say("press Shift+Tab")
    yield [{ key: "Tab", mods: SHIFT }]
  },
  async *"style by keyboard"(c) {
    const [from, to, shape] = wordRange(c)
    yield* range(c, from, to)
    const [name, key] = c.r.pick(STYLE_KEYS)
    c.say(`press ${name} on ${shape}`)
    yield [key]
  },
  async *"style by toolbar"(c) {
    const [from, to, shape] = wordRange(c)
    yield* range(c, from, to)
    const name = c.r.pick(TOOLBAR_STYLES)
    const button = await until(() => byLabel(name))
    c.say(`click ${name} on ${shape}`)
    yield [click(button)]
  },
  async *"style, then type"(c) {
    yield* caret(c, spot(c, isInline))
    const [name, key] = c.r.pick(STYLE_KEYS)
    c.say(`press ${name}`)
    yield [key]
    yield* write(c, plain(c.r))
    c.say(`press ${name}`)
    yield [key]
    yield* write(c, plain(c.r))
  },
  async *"toolbar block type"(c) {
    yield* caret(c, spot(c))
    if (c.r.chance(0.25)) {
      const select = await until(() => byLabel("Block type"))
      yield [click(select)]
      const options = await until(() => {
        const list = [...document.querySelectorAll('[role="option"]')].filter(isShown)
        return list.length ? list : null
      })
      const option = c.r.pick(options)
      c.say(`choose ${option.textContent} as the block type`)
      yield [click(option)]
      return
    }
    const name = c.r.pick(TOOLBAR_BLOCKS)
    const button = await until(() => byLabel(name))
    c.say(`click ${name}`)
    yield [click(button)]
  },
  async *"toolbar on several blocks"(c) {
    const list = spots(c, isInline)
    if (list.length < 2) throw new Missed("one block")
    const i = c.r.below(list.length - 1)
    const j = Math.min(i + 1 + c.r.below(3), list.length - 1)
    yield* range(c, list[i].start + c.r.below(list[i].node.content.size + 1), list[j].start + c.r.below(list[j].node.content.size + 1))
    const name = c.r.pick([...TOOLBAR_BLOCKS, ...TOOLBAR_STYLES])
    const button = await until(() => byLabel(name))
    c.say(`click ${name}`)
    yield [click(button)]
  },
  async *"toolbar table"(c) {
    yield* caret(c, spot(c))
    c.say("click Table")
    yield [click(await until(() => byLabel("Table")))]
    const cell = spot(c, (n) => n.type.name === "tableParagraph")
    yield* caret(c, cell)
    yield* write(c, plain(c.r))
    c.say("press Tab")
    yield [{ key: "Tab" }]
    yield* write(c, c.r.chance(0.3) ? typed(c.r) : plain(c.r))
  },
  async *"toolbar link"(c) {
    const [from, to, shape] = wordRange(c)
    yield* range(c, from, to)
    yield [click(await until(() => byLabel("Link")))]
    await until(() => document.activeElement?.getAttribute("aria-label") === "URL")
    const url = c.r.pick(["https://example.com/a", "https://example.com/a?b=c&d=(e)#f", "/projects/1", "https://example.com/a b"])
    c.say(`link ${shape} to ${url}`)
    yield [{ type: url }, { key: "Enter" }]
    await until(() => !document.querySelector('[role="dialog"]'))
  },
  async *"slash menu"(c) {
    const s = spot(c, isInline)
    // The menu opens on an empty line
    yield* caret(c, s, s.node.content.size)
    if (s.node.content.size) yield [{ key: "Enter" }]
    const item = c.r.pick(["heading 1", "heading 2", "heading 5", "quote", "numbered", "bullet", "check", "paragraph", "code", "table", "image", "emoji", "divider", "toggle", ""])
    c.say(`choose /${item}`)
    yield [{ type: `/${item}` }]
    await until(() => document.querySelector(".bn-suggestion-menu, .bn-grid-suggestion-menu"))
    if (!item) yield Array.from({ length: c.r.below(12) }, () => ({ key: "ArrowDown" }))
    yield [{ key: "Enter" }]
    yield* write(c, { ...plain(c.r), literal: false })
  },
  async *"block menu"(c) {
    const handle = yield* hoverBlock(c)
    yield [click(handle)]
    if (c.r.chance(0.3)) {
      const field = await until(() => document.querySelector<HTMLInputElement>(".bn-anchor-field input"))
      const id = c.r.pick(["sec-1", "a b", "x}", "Ünï", "rule-7"])
      c.say(`set the anchor to ${id}`)
      yield [{ click: middle(field), count: 3 }, { type: id }, { key: "Escape" }]
      return
    }
    yield* menuItem(c)
    yield [{ key: "Escape" }]
  },
  async *"drag a block"(c) {
    const handle = yield* hoverBlock(c)
    const target = spot(c)
    const box = middle(handle)
    const [x, y] = pointAt(c, target.start)
    // Scrolling moved the handle's block away
    if (Math.abs(middle(handle)[1] - box[1]) > 1) throw new Missed("scrolled")
    c.say(`drop it by ${target.node.type.name} ${show(target.node.textContent)}`)
    yield [{ drag: [...box, x + c.r.below(120), y + c.r.below(20) - 10], native: true }]
  },
  async *"move a block"(c) {
    yield* caret(c, spot(c))
    const key = c.r.pick(["ArrowUp", "ArrowDown"])
    c.say(`press Ctrl+Shift+${key}`)
    yield [{ key, mods: CTRL | SHIFT }]
  },
  async *undo(c) {
    const times = 1 + c.r.below(5)
    c.say(`undo ${times} times`)
    yield Array.from({ length: times }, () => ({ key: "z", mods: CTRL }))
    const again = c.r.below(times + 1)
    c.say(`redo ${again} times`)
    yield Array.from({ length: again }, () => (c.r.chance(0.5) ? { key: "y", mods: CTRL } : { key: "Z", mods: CTRL | SHIFT }))
  },
  async *"input method"(c) {
    yield* caret(c, spot(c))
    const steps = c.r.pick([["n", "ni", "に", "日本"], ["´", "é"], ["k", "ka", "か", "漢字 "], ["ㅎ", "하", "한"]])
    c.say(`compose ${steps.at(-1)}`)
    yield* adds(c, steps.at(-1)!, [{ compose: steps }])
    yield* write(c, plain(c.r))
    // The editor lets an input method settle before it reads what was typed
    await new Promise((resolve) => setTimeout(resolve, 60))
  },
  async *"paste HTML"(c) {
    yield* caret(c, spot(c))
    const source = html(c.r)
    c.say(`paste HTML ${JSON.stringify(source)}`)
    fillClipboard({ "text/html": source, "text/plain": textOf(source) })
    // A picture arrives with its description
    const page = new DOMParser().parseFromString(source, "text/html")
    // Code takes the plain text, where a picture has none
    const alts = c.view.state.selection.$from.parent.type.name === "codeBlock" ? "" : [...page.images].map((img) => img.alt).join(" ")
    yield* adds(c, `${textOf(source)} ${alts}`, [{ key: "v", mods: CTRL }], page.querySelectorAll("hr").length)
  },
  async *"paste text"(c) {
    yield* caret(c, spot(c))
    const source = markdown(c.r)
    c.say(`paste text ${JSON.stringify(source.text)}`)
    fillClipboard({ "text/plain": source.text })
    if (source.literal) yield* adds(c, source.text, [{ key: "v", mods: CTRL }])
    else yield [{ key: "v", mods: CTRL }]
  },
  async *"paste over a selection"(c) {
    const [from, to] = wordRange(c)
    yield* range(c, from, to)
    const text = c.r.pick(["https://example.com/a", "two words", "x\ny", "x\n\ny"])
    c.say(`paste text ${JSON.stringify(text)}`)
    fillClipboard({ "text/plain": text })
    yield [{ key: "v", mods: CTRL }]
  },
  async *"copy or cut, and paste"(c) {
    const list = spots(c)
    if (!list.length) throw new Missed("no text")
    const i = c.r.below(list.length)
    const j = Math.min(i + c.r.below(3), list.length - 1)
    const from = list[i].start + c.r.below(list[i].node.content.size + 1)
    const to = list[j].start + c.r.below(list[j].node.content.size + 1)
    yield* range(c, Math.min(from, to), Math.max(from, to))
    const key = c.r.pick(["c", "x"])
    c.say(`press Ctrl+${key.toUpperCase()}`)
    yield [{ key, mods: CTRL }]
    yield* caret(c, spot(c))
    c.say("press Ctrl+V")
    yield [{ key: "v", mods: CTRL }]
  },
  async *"replace a selection"(c) {
    const list = spots(c)
    if (!list.length) throw new Missed("no text")
    const i = c.r.below(list.length)
    const j = Math.min(i + c.r.below(3), list.length - 1)
    const a = list[i].start + c.r.below(list[i].node.content.size + 1)
    const b = list[j].start + c.r.below(list[j].node.content.size + 1)
    yield* range(c, Math.min(a, b), Math.max(a, b))
    const how = c.r.weighted({ Backspace: 3, Delete: 1, Enter: 1, type: 3 })
    if (how === "type") yield* write(c, plain(c.r))
    else {
      c.say(`press ${how}`)
      yield [{ key: how }]
    }
  },
  async *"drag a selection"(c) {
    const [from, to] = wordRange(c)
    yield* range(c, from, to)
    const start = pointAt(c, Math.floor((from + to) / 2))
    const target = spot(c, isInline)
    const end = pointAt(c, target.start + c.r.below(target.node.content.size + 1))
    c.say(`drop it in ${target.node.type.name} ${show(target.node.textContent)}`)
    yield [{ drag: [...start, ...end], native: true }]
  },
  async *"select everything"(c) {
    yield* caret(c, spot(c))
    const times = 1 + c.r.below(2)
    yield Array.from({ length: times }, () => ({ key: "a", mods: CTRL }))
    const [name, key] = c.r.pick([...STYLE_KEYS, ["Tab", { key: "Tab" }], ["Backspace", { key: "Backspace" }]] as const)
    c.say(`press Ctrl+A ${times} times, then ${name}`)
    yield [key]
  },
  async *"table menu"(c) {
    yield* hoverCell(c)
    const handles = await until(() => {
      const list = [...document.querySelectorAll(".bn-table-handle")].filter(isShown)
      return list.length ? list : null
    })
    const handle = c.r.below(handles.length)
    c.say(`open table handle ${handle}`)
    yield [click(handles[handle])]
    yield* menuItem(c)
    yield [{ key: "Escape" }]
  },
  async *"grow a table"(c) {
    yield* hoverCell(c)
    const buttons = await until(() => {
      const list = [...document.querySelectorAll(".bn-extend-button")].filter(isShown)
      return list.length ? list : null
    })
    const button = c.r.below(buttons.length)
    c.say(`click extend button ${button}`)
    yield [click(buttons[button])]
  },
  async *"select table cells"(c) {
    const cells = [...c.view.dom.querySelectorAll("td, th")]
    if (cells.length < 2) throw new Missed("no table")
    const i = c.r.below(cells.length)
    const a = middle(cells[i])
    const b = middle(cells[Math.min(i + 1 + c.r.below(4), cells.length - 1)])
    c.say("drag over table cells")
    yield [{ drag: [...a, ...b] }]
    const [name, key] = c.r.pick([...STYLE_KEYS, ["Backspace", { key: "Backspace" }]] as const)
    c.say(`press ${name}`)
    yield [key]
  },
  async *"keys in a table"(c) {
    const cell = spot(c, (n) => n.type.name === "tableParagraph")
    yield* caret(c, cell)
    const key = c.r.pick([{ key: "Enter" }, { key: "Enter", mods: SHIFT }, { key: "Tab" }, { key: "Tab", mods: SHIFT }, { key: "ArrowDown" }])
    c.say(`press ${key.mods ? "Shift+" : ""}${key.key} in a cell`)
    yield [key]
    yield* write(c, c.r.chance(0.3) ? typed(c.r) : plain(c.r))
  },
  async *"edit source"(c) {
    const areas = [...c.view.dom.querySelectorAll<HTMLTextAreaElement>("textarea")]
    if (!areas.length) throw new Missed("no source block")
    const area = c.r.pick(areas)
    yield [click(area)]
    const at = c.r.below(area.value.length + 1)
    area.setSelectionRange(at, at)
    const text = c.r.pick(["x", "<b>", " a b ", "**c**", "# d"])
    c.say(`type ${show(text)} in a source block at ${at}`)
    yield [{ type: text }]
    if (c.r.chance(0.4)) yield [{ key: "Enter" }, { type: "new line" }]
  },
  async *"write in a callout"(c) {
    const s = spot(c, (n) => n.type.name === "callout")
    yield* caret(c, s)
    yield* write(c, plain(c.r))
    if (c.r.chance(0.5)) {
      c.say("press Enter")
      yield [{ key: "Enter" }]
      yield* write(c, plain(c.r))
    }
  },
  async *"floating toolbar"(c) {
    const [from, to] = wordRange(c)
    yield* range(c, from, to)
    const buttons = await until(() => {
      const list = [...document.querySelectorAll(".bn-formatting-toolbar button:not([disabled])")].filter(isShown)
      return list.length ? list : null
    })
    const i = c.r.below(buttons.length)
    c.say(`click floating toolbar button ${i} ${show(buttons[i].getAttribute("aria-label") ?? buttons[i].textContent)}`)
    yield [click(buttons[i])]
    await new Promise((resolve) => setTimeout(resolve, 30))
    if (document.querySelector('[role="menuitem"], [role="menuitemcheckbox"]')) yield* menuItem(c)
    else if (document.activeElement instanceof HTMLInputElement) yield [{ type: "https://example.com/a" }, { key: "Enter" }]
    yield [{ key: "Escape" }]
  },
}

/** How often each action is picked. Writing, pasting and styling lead, as they do for a person. */
export const WEIGHTS: Record<string, number> = {
  "type text": 14,
  "type at the end of a block": 8,
  "type Markdown": 8,
  "new block": 12,
  Enter: 6,
  "Shift+Enter": 4,
  Backspace: 6,
  Delete: 4,
  Tab: 5,
  "Shift+Tab": 3,
  "style by keyboard": 8,
  "style by toolbar": 3,
  "style, then type": 3,
  "toolbar block type": 4,
  "toolbar on several blocks": 2,
  "toolbar table": 1,
  "toolbar link": 1.5,
  "slash menu": 2,
  "block menu": 1,
  "drag a block": 1.5,
  "move a block": 1.5,
  undo: 4,
  "input method": 2,
  "paste HTML": 6,
  "paste text": 6,
  "paste over a selection": 2,
  "copy or cut, and paste": 3,
  "replace a selection": 4,
  "drag a selection": 1,
  "select everything": 1,
  "table menu": 1,
  "grow a table": 0.5,
  "select table cells": 0.7,
  "keys in a table": 2,
  "edit source": 1,
  "write in a callout": 1.5,
  "floating toolbar": 1.5,
}
