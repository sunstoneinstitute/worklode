import { type EditorState, Plugin, PluginKey, Selection, TextSelection, type Transaction } from "prosemirror-state"
import { clearSelected, crossesCells } from "./cells"
import { emoji } from "./emoji"

// Keeps the document one that Markdown can store, after every transaction,
// however the change came: typing, paste, drag, undo, a menu or an API call.
// It never drops text and never moves it past other text. What it does:
//
// - Only list items and callouts hold other blocks. The children of any other
//   block move out to follow it.
// - A heading is one line: a line break in it becomes a space.
// - A list item is not empty above a paragraph: Markdown has one form for the
//   two, so the paragraph's text moves into it once the cursor is elsewhere.
// - A table has a header row, no header column and no merged cells, and a cell
//   holds one paragraph.
// - A numbered item that does not start its list has no number of its own.
// - In what was just typed or pasted, text that Markdown reads as something
//   else becomes that thing where the writer sees it: `&copy;` is ©, `:tada:`
//   is 🎉, and `{#id}` at the end of a heading is its anchor. After a "`" that
//   may start a code span this waits until the cursor leaves the block.

type Node = EditorState["doc"]
type Range = { from: number; to: number }

const HOLDS_BLOCKS = new Set(["bulletListItem", "numberedListItem", "checkListItem", "callout"])
/** Whether a block of this type may have children */
export const holdsBlocks = (type: string) => HOLDS_BLOCKS.has(type)

/** The blocks whose own line is stored as the first paragraph in them. A checkbox and a callout keep their own line. */
export const TAKES_PARAGRAPH = new Set(["bulletListItem", "numberedListItem"])

// The parser reads a body nested deeper than 32 (model.MaxBlockNesting) as
// plain text. A quote or a code block in the last level counts too.
const MAX_NESTING = 30

interface Pending {
  /** Written while an input method is composing, and not looked at yet */
  composed: Range[]
  /** Written in the block the cursor is in, since it came there */
  written: Range[]
}

const key = new PluginKey<Pending>("storable")
type Meta = "check" | "leave"

/** A transaction that has a document made storable though it changes nothing itself */
export const checkAll = (state: EditorState) => state.tr.setMeta(key, "check" satisfies Meta).setMeta("addToHistory", false)

/** A transaction that has text converted which waits for the cursor to leave its block */
export const finishText = (state: EditorState) => state.tr.setMeta(key, "leave" satisfies Meta)

/** `anchors`: whether a heading's `{#id}` is read, as it is in a document or rule body and not in a task's */
export function storable({ anchors }: { anchors: boolean }) {
  // An input method owns the text node it writes in until it is done, so
  // nothing is changed before then. `settling` runs from its end until the
  // text is taken over from the page. Both outlive the plugin's view, which
  // the editor makes anew with every change of its plugins.
  let composing = false
  let settling: ReturnType<typeof setTimeout> | undefined
  const settle = () => {
    clearTimeout(settling)
    settling = undefined
    composing = false
  }
  return new Plugin<Pending>({
    key,
    state: {
      init: () => ({ composed: [], written: [] }),
      apply(tr, prev, before, after) {
        const changed = changedRanges(tr)
        const map = (ranges: Range[]) => (tr.docChanged ? ranges.map((r) => mapRange(tr, r)) : ranges)
        const left = leftBlock(tr, before, after)
        return {
          composed: composing ? [...map(prev.composed), ...changed] : [],
          written: left ? [] : join([...map(prev.written), ...changed]),
        }
      },
    },
    view: (view) => {
      const settleSoon = () => {
        clearTimeout(settling)
        // ProseMirror reads the composed text from the page 20 ms after the end
        settling = setTimeout(() => {
          settle()
          view.dispatch(view.state.tr.setMeta(key, "check" satisfies Meta))
        }, 50)
      }
      const listeners = {
        compositionstart() {
          settle()
          composing = true
        },
        compositionend: settleSoon,
        blur() {
          if (settling || (!composing && key.getState(view.state)?.written.length)) view.dispatch(finishText(view.state))
        },
      }
      const { dom } = view
      for (const [name, listener] of Object.entries(listeners)) dom.addEventListener(name, listener)
      if (settling) settleSoon()
      return {
        destroy() {
          clearTimeout(settling)
          for (const [name, listener] of Object.entries(listeners)) dom.removeEventListener(name, listener)
        },
      }
    },
    props: {
      handleTextInput(view, _from, _to, text) {
        if (!crossesCells(view.state)) return false
        view.dispatch(clearSelected(view.state).insertText(text).scrollIntoView())
        return true
      },
    },
    appendTransaction(trs, before, state) {
      // Whoever asks for the finished text, to save it, can't wait
      if (settling && trs.some((tr) => tr.getMeta(key) === "leave")) settle()
      if (composing) return
      const last = trs.at(-1)!
      // `before` is the state before `trs`, or before the ones not seen here yet
      const pending = key.getState(before)!
      const left = trs.some((tr) => tr.getMeta(key) === "leave") || leftBlock(last, before, state)
      if (!left && !trs.some((tr) => tr.docChanged || tr.getMeta(key))) return
      const tr = state.tr
      let { composed: ranges, written } = pending
      for (const t of trs) {
        ranges = ranges.map((r) => mapRange(t, r))
        written = written.map((r) => mapRange(t, r))
        // Undo brings back what was there, so it converts nothing
        if (!t.getMeta("history$")) ranges = [...ranges, ...changedRanges(t)]
      }
      ranges = [...ranges, ...formerCode(trs, before.doc, state.doc)]
      if (left && written.length) convertText(tr, written, false)
      if (ranges.length) convertText(tr, ranges.map((r) => mapRange(tr, r)), true)
      fixBlocks(tr, anchors)
      if (!tr.docChanged) return
      return state.storedMarks ? tr.setStoredMarks(state.storedMarks) : tr
    },
  })
}

/** The text of code blocks that is code no more, and now stands for what Markdown reads in it */
function formerCode(trs: readonly Transaction[], before: Node, after: Node): Range[] {
  if (!trs.some((tr) => tr.docChanged && !tr.getMeta("history$"))) return []
  const ranges: Range[] = []
  before.descendants((node, pos) => {
    if (node.type.spec.code && node.content.size) {
      const range = trs.reduce((r, tr) => mapRange(tr, r), { from: pos + 1, to: pos + 1 + node.content.size })
      if (range.to > range.from && !after.resolve(range.to).parent.type.spec.code) ranges.push(range)
    }
    return !node.isTextblock && node.type.name !== "table"
  })
  return ranges
}

/** Whether the cursor went to another block, or out of the editor */
function leftBlock(tr: Transaction, before: EditorState, after: EditorState) {
  if (tr.getMeta(key) === "leave") return true
  const start = ({ selection: { $head } }: EditorState) => $head.start()
  return tr.mapping.map(start(before), -1) !== start(after)
}

/** The ranges, with those that touch as one */
function join(ranges: Range[]): Range[] {
  const joined: Range[] = []
  for (const r of ranges.toSorted((a, b) => a.from - b.from)) {
    const last = joined.at(-1)
    if (last && r.from <= last.to) last.to = Math.max(last.to, r.to)
    else joined.push({ ...r })
  }
  return joined
}

const mapRange = (tr: Transaction, r: Range): Range => ({ from: tr.mapping.map(r.from, -1), to: tr.mapping.map(r.to, 1) })

/** The parts of the new document that `tr` wrote, and the points where it deleted */
function changedRanges(tr: Transaction): Range[] {
  const ranges: Range[] = []
  tr.mapping.maps.forEach((map, i) => {
    const later = tr.mapping.slice(i + 1)
    map.forEach((_from, _to, from, to) => ranges.push({ from: later.map(from, -1), to: later.map(to, 1) }))
  })
  return ranges
}

// ── Blocks ─────────────────────────────────────────────────────────────────

function fixBlocks(tr: Transaction, anchors: boolean) {
  const root = tr.doc.firstChild!
  if (!groupIsStorable(root, 0, anchors)) fixGroup(tr, 0, 0, anchors)
  fillOwnLines(tr)
}

// A no-break space is text
const hasText = (node: Node) => /[^ \t\n]/.test(node.textContent)

/** The first block of a group that is stored: an empty paragraph isn't */
function firstStored(group: Node): { node: Node | null; offset: number } {
  let offset = 0
  for (const node of group.children) {
    const isEmpty = node.childCount === 1 && node.firstChild!.type.name === "paragraph" && !hasText(node)
    if (!isEmpty) return { node, offset }
    offset += node.nodeSize
  }
  return { node: null, offset }
}

function fillOwnLines(tr: Transaction) {
  const { selection } = tr
  const empty: number[] = []
  tr.doc.descendants((node, pos) => {
    if (node.isTextblock || node.type.name === "table") return false
    if (node.type.name !== "blockContainer") return true
    const [own, group] = node.children
    if (!TAKES_PARAGRAPH.has(own.type.name) || !group || firstStored(group).node?.firstChild!.type.name !== "paragraph") return true
    if (hasText(own) || selection.$from.parent === own || selection.$to.parent === own) return true
    empty.push(pos + 1)
    return true
  })
  for (const own of empty.reverse()) {
    const start = own + tr.doc.nodeAt(own)!.nodeSize
    const group = tr.doc.nodeAt(start)!
    const { node, offset } = firstStored(group)
    const [first, kids] = node!.children
    const { anchor, head } = tr.selection
    const at = start + 1 + offset
    const text = at + 2
    const inText = (pos: number) => pos >= text && pos <= text + first.content.size
    if (group.childCount === 1 && !kids) tr.delete(start, start + group.nodeSize)
    else tr.replaceWith(at, at + node!.nodeSize, kids?.content ?? [])
    tr.replaceWith(own + 1, start - 1, first.content)
    if (inText(anchor) && inText(head)) tr.setSelection(TextSelection.create(tr.doc, own + 1 + anchor - text, own + 1 + head - text))
  }
}

// A group's children are containers: a block's content, then a group of its own children
function groupIsStorable(group: Node, depth: number, anchors: boolean): boolean {
  let previous = ""
  for (let i = 0; i < group.childCount; i++) {
    const container = group.child(i)
    const content = container.firstChild!
    if (contentProblem(content, previous, anchors)) return false
    if (container.childCount > 1) {
      if (!holdsBlocks(content.type.name) || depth >= MAX_NESTING) return false
      if (!groupIsStorable(container.child(1), depth + 1, anchors)) return false
    }
    previous = content.type.name
  }
  return true
}

function fixGroup(tr: Transaction, groupPos: number, depth: number, anchors: boolean) {
  let pos = groupPos + 1
  let previous = ""
  while (pos < groupPos + tr.doc.nodeAt(groupPos)!.nodeSize - 1) {
    const content = tr.doc.nodeAt(pos + 1)!
    const type = content.type.name
    if (contentProblem(content, previous, anchors)) fixContent(tr, pos + 1, previous, anchors)
    const container = tr.doc.nodeAt(pos)!
    if (container.childCount > 1) {
      const kids = pos + 1 + container.firstChild!.nodeSize
      if (holdsBlocks(type) && depth < MAX_NESTING) fixGroup(tr, kids, depth + 1, anchors)
      else liftGroup(tr, kids)
    }
    previous = type
    pos += tr.doc.nodeAt(pos)!.nodeSize
  }
}

/** Moves the blocks of the group at `pos` out of its container, to follow it in order */
function liftGroup(tr: Transaction, pos: number) {
  const first = tr.doc.resolve(pos + 1)
  const last = tr.doc.resolve(pos + tr.doc.nodeAt(pos)!.nodeSize - 1)
  const range = first.blockRange(last, (node) => node === first.parent)!
  tr.lift(range, first.depth - 2)
}

const ANCHOR = /[ \t]*\{#([\w.:-]+)\}[ \t]*$/

function headingAnchor(heading: Node) {
  const text = blockText(heading)
  const match = ANCHOR.exec(text)
  // A heading of nothing but an anchor stays text, for want of a title
  if (!match?.index || escaped(text, match.index + match[0].indexOf("{"))) return null
  return sameMarks(heading, match.index, text.length) ? match : null
}

function contentProblem(node: Node, previous: string, anchors: boolean): boolean {
  switch (node.type.name) {
    case "heading":
      return /\n/.test(blockText(node)) || (anchors ? !!headingAnchor(node) : !!node.attrs.anchor)
    case "numberedListItem": {
      const { start } = node.attrs
      return start !== undefined && start !== null && (previous === "numberedListItem" || !(start > 1 && start < 1e9))
    }
    case "table":
      return !tableIsStorable(node)
    default:
      return false
  }
}

function fixContent(tr: Transaction, pos: number, previous: string, anchors: boolean) {
  const node = tr.doc.nodeAt(pos)!
  switch (node.type.name) {
    case "heading": {
      const { schema } = tr.doc.type
      const text = blockText(node)
      for (const { index } of text.matchAll(/\n/g)) {
        const at = pos + 1 + index
        tr.replaceWith(at, at + 1, schema.text(" ", node.nodeAt(index)!.marks))
      }
      const match = anchors ? headingAnchor(tr.doc.nodeAt(pos)!) : null
      if (match) tr.setNodeAttribute(pos, "anchor", match[1]).delete(pos + 1 + match.index, pos + 1 + text.length)
      if (!anchors && node.attrs.anchor) tr.setNodeAttribute(pos, "anchor", "")
      return
    }
    case "numberedListItem":
      if (contentProblem(node, previous, anchors)) tr.setNodeAttribute(pos, "start", undefined)
      return
    case "table":
      fixTable(tr, pos)
  }
}

// ── Tables ─────────────────────────────────────────────────────────────────

const cellType = (row: number) => (row === 0 ? "tableHeader" : "tableCell")
const isPlain = (cell: Node) => cell.attrs.colspan === 1 && cell.attrs.rowspan === 1 && cell.childCount === 1

function tableIsStorable(table: Node) {
  const width = table.firstChild!.childCount
  for (let r = 0; r < table.childCount; r++) {
    const row = table.child(r)
    if (row.childCount !== width) return false
    for (let c = 0; c < width; c++) if (row.child(c).type.name !== cellType(r) || !isPlain(row.child(c))) return false
  }
  return true
}

function fixTable(tr: Transaction, pos: number) {
  const { nodes } = tr.doc.type.schema
  const table = tr.doc.nodeAt(pos)!
  // Where each cell lands once the merged ones take only their first place
  const grid: Node[][] = Array.from({ length: table.childCount }, () => [])
  let width = 0
  table.forEach((row, _offset, r) => {
    let c = 0
    row.forEach((cell) => {
      while (grid[r][c]) c++
      const { colspan, rowspan, colwidth } = cell.attrs
      const paragraph = joinParagraphs(cell)
      for (let y = r; y < Math.min(r + rowspan, grid.length); y++) {
        for (let x = c; x < c + colspan; x++) {
          const first = y === r && x === c
          grid[y][x] = nodes[cellType(y)].create({ colwidth: colwidth ? [colwidth[x - c]] : null }, first ? paragraph : nodes.tableParagraph.create())
        }
      }
      c += colspan
      width = Math.max(width, c)
    })
  })
  const rows = grid.map((cells, r) =>
    nodes.tableRow.create(null, Array.from({ length: width }, (_, c) => cells[c] ?? nodes[cellType(r)].create(null, nodes.tableParagraph.create()))),
  )
  const fixed = nodes.table.create(table.attrs, rows)
  if (table.content.size === fixed.content.size && everyCell(table, isPlain)) {
    // Only the kind of some cells differs. Changing that alone keeps the selection.
    table.forEach((row, rowAt, r) => {
      row.forEach((cell, cellAt) => {
        const type = nodes[cellType(r)]
        if (cell.type !== type) tr.setNodeMarkup(pos + 1 + rowAt + 1 + cellAt, type)
      })
    })
    return
  }
  const { from } = tr.selection
  const inside = from > pos && from < pos + table.nodeSize
  tr.replaceWith(pos, pos + table.nodeSize, fixed)
  if (inside) {
    tr.setSelection(Selection.near(tr.doc.resolve(Math.min(from, pos + fixed.nodeSize - 4)), -1))
  }
}

const everyCell = (table: Node, test: (cell: Node) => boolean) => table.children.every((row) => row.children.every(test))

/** A cell's paragraphs as one, a line break between them */
function joinParagraphs(cell: Node) {
  const { nodes } = cell.type.schema
  const inline: Node[] = []
  for (const paragraph of cell.children) {
    if (!paragraph.content.size) continue
    if (inline.length) inline.push(nodes.hardBreak.create())
    inline.push(...paragraph.children)
  }
  return nodes.tableParagraph.create(null, inline)
}

// ── Text ───────────────────────────────────────────────────────────────────

/** A block's text, one character for each position in it. A line break is "\n". */
const blockText = (block: Node) => block.textBetween(0, block.content.size, undefined, "\n")

const escaped = (text: string, at: number) => /(?:^|[^\\])(?:\\\\)*\\$/.test(text.slice(0, at))

/** Whether the text between two offsets has one set of styles, with no code in it */
function sameMarks(block: Node, from: number, to: number) {
  const { marks } = block.nodeAt(from)!
  if (marks.some((m) => m.type.name === "code")) return false
  let same = true
  block.nodesBetween(from, to, (node) => {
    same &&= node.isText && node.marks.length === marks.length && node.marks.every((m, i) => m.eq(marks[i]))
  })
  return same
}

interface Change {
  from: number
  to: number
  /** "\n" is a line break */
  text: string
  /** Given: the text stays, and gets a link to this */
  href?: string
}

/** `typing`: the writer may still close a code span */
function convertText(tr: Transaction, ranges: Range[], typing: boolean) {
  const done = new Set<number>()
  const changes: { pos: number; block: Node; changes: Change[] }[] = []
  for (const { from, to } of ranges) {
    const size = tr.doc.content.size
    tr.doc.nodesBetween(Math.min(from, size), Math.min(to, size), (block, pos) => {
      if (!block.isTextblock) return true
      if (done.has(pos)) return false
      done.add(pos)
      // Only what the change touches: text loaded as it was stays so
      const near = ranges.map((r) => ({ from: r.from - pos - 1, to: r.to - pos - 1 }))
      const touched = (c: Change) => near.some((r) => c.from < r.to && c.to > r.from)
      const found = textChanges(block, typing).filter(touched)
      if (found.length) changes.push({ pos: pos + 1, block, changes: found })
      return false
    })
  }
  // Last first, so the positions of the others hold
  changes.sort((a, b) => b.pos - a.pos)
  const { schema } = tr.doc.type
  for (const { pos, block, changes: list } of changes) {
    for (const { from, to, text, href } of list.sort((a, b) => b.from - a.from)) {
      const { marks } = block.nodeAt(from)!
      if (href) tr.addMark(pos + from, pos + to, schema.marks.link.create({ href }))
      else if (!text) tr.delete(pos + from, pos + to)
      else if (text === "\n" && !block.type.spec.code) tr.replaceWith(pos + from, pos + to, schema.nodes.hardBreak.create())
      else tr.replaceWith(pos + from, pos + to, schema.text(text, marks))
    }
  }
}

// Line ends of other systems, and characters that show as nothing and that no
// Markdown file holds
const LINE_ENDS = /\r\n|[\r\v\f\u2028\u2029]/g
// oxlint-disable-next-line no-control-regex
const CONTROLS = /[\0-\x08\x0e-\x1f\x7f]/g
const ENTITY = /&(?:#[xX][0-9a-fA-F]{1,6}|#\d{1,7}|[A-Za-z][A-Za-z0-9]*);/g
const SHORTCODE = /:(?=([A-Za-z0-9_+-]+):)/g
// The bare URLs that the parser links (goldmark's Linkify)
const URL = /(?<=^|[\s*_~(])(?:(?:https?|ftp):\/\/|www\.)[-\w@:%.+~#=]{1,256}\.[a-z]+(?::\d+)?(?:[/#?][-\w@:%+.~#$!?&/=();,'">^{}[\]`]*)?/g

function textChanges(block: Node, typing: boolean): Change[] {
  const text = blockText(block)
  const changes: Change[] = []
  if (block.type.spec.code) {
    for (const m of text.matchAll(/\r\n?|\0/g)) changes.push({ from: m.index, to: m.index + m[0].length, text: m[0] === "\0" ? "" : "\n" })
    return changes
  }
  for (const m of text.matchAll(LINE_ENDS)) changes.push({ from: m.index, to: m.index + m[0].length, text: "\n" })
  for (const m of text.matchAll(CONTROLS)) changes.push({ from: m.index, to: m.index + 1, text: "" })
  const read = (from: number, raw: string, value: string | undefined) => {
    const to = from + raw.length
    if (value === undefined || escaped(text, from) || !sameMarks(block, from, to)) return
    const { marks } = block.nodeAt(from)!
    const url = urlAt(block, text, from, to)
    if (url) {
      // The characters belong to the address, and in a link they stay as they are
      const linked = marks.some((m) => m.type.name === "link")
      if (!typing && !linked && !changes.some((c) => c.from === url.from)) changes.push(url)
      return
    }
    if (typing && codeOpen(block, text, from)) return
    changes.push({ from, to, text: value })
  }
  for (const m of text.matchAll(ENTITY)) read(m.index, m[0], entity(m[0]))
  let end = 0
  for (const m of text.matchAll(SHORTCODE)) {
    // One shortcode's last colon does not start another
    if (m.index < end || !emoji[m[1]]) continue
    end = m.index + m[1].length + 2
    read(m.index, `:${m[1]}:`, emoji[m[1]])
  }
  return changes
}

/** The bare URL that holds `from` to `to`, as a link to itself. A URL ends with its formatting. */
function urlAt(block: Node, text: string, from: number, to: number): Change | undefined {
  const { node, offset } = block.childAfter(from)
  const run = text.slice(offset, offset + node!.nodeSize)
  for (const m of run.matchAll(URL)) {
    const start = offset + m.index
    if (start > from || from >= start + m[0].length) continue
    // Directly after code or a link it is plain text
    const before = start === offset && offset > 0 ? block.nodeAt(offset - 1)!.marks : []
    if (before.some((mark) => mark.type.name === "code" || mark.type.name === "link")) return
    const end = Math.max(to, start + m[0].replace(/[).,:;!?'"*_~\]]+$/, "").length)
    const address = text.slice(start, end)
    return { from: start, to: end, text: address, href: address.startsWith("www.") ? `http://${address}` : address }
  }
  return undefined
}

/** Whether a "`" before `at` waits for its pair */
function codeOpen(block: Node, text: string, at: number) {
  let open = false
  for (const { index } of text.slice(0, at).matchAll(/`/g)) {
    if (!escaped(text, index) && !block.nodeAt(index)!.marks.some((m) => m.type.name === "code")) open = !open
  }
  return open
}

/** The characters an entity stands for, as goldmark reads it; undefined for text that only looks like one */
function entity(raw: string): string | undefined {
  if (raw[1] === "#") {
    const hex = /[xX]/.test(raw[2])
    const n = parseInt(raw.slice(hex ? 3 : 2), hex ? 16 : 10)
    const valid = n > 0 && n <= 0x10ffff && (n < 0xd800 || n > 0xdfff)
    return plain(valid ? String.fromCodePoint(n) : "\uFFFD")
  }
  const html = document.createElement("textarea")
  html.innerHTML = raw
  // The browser also reads the start of an unknown name: `&notit;` as ¬it;
  if (html.value === raw || (html.value.endsWith(";") && raw !== "&semi;")) return undefined
  return plain(html.value)
}

// An entity can stand for a character that the editor itself cannot hold in a line
const plain = (s: string) => s.replace(/[\n\r\v\f\u2028\u2029]/g, " ").replace(CONTROLS, "\uFFFD")
