import { BLOCK_LEVEL_SUGGESTION_GROUP, BlockNoteEditor, blockToNode } from "@blocknote/core"
import { Mark as TiptapMark } from "@tiptap/core"
import { Fragment, Mark, type Node, type Schema } from "prosemirror-model"
import { Plugin } from "prosemirror-state"
import { Decoration, DecorationSet } from "prosemirror-view"
import type { Blocks } from "./BodyEditor"
import type { ViewEditor } from "./BodyView"
import { codeColours } from "./code-colours"
import { viewOptions } from "./view-schema"

// The changes between two versions of a body as one read-only document
// (WL-REQ-1912): blocks are paired by how much of their text they share, and a
// pair is compared word by word. BlockNote's own version diff is not used: it
// pairs blocks by type alone and compares letters, so one added paragraph
// turned the unchanged ones after it into fragments of each other.

/** Text shared by two blocks, 0 to 1, from which they are one block that changed */
const SAME_BLOCK = 0.4
/** Letters in the longest shared word that a rewording around it takes in ("the") */
const SMALL_WORD = 3
/** Past these an exact comparison costs too much: the stretch shows as removed and added */
const MAX_EDITS = 1500
const MAX_PAIRS = 250_000

type Editor = { tryParseHTMLToBlocks: (html: string) => unknown[] }

// ---- Marks ----

// A mark over words, or (block) over a whole block. `note` says in words what
// changed when the text did not.
const changeMark = (name: string, tag: string) =>
  TiptapMark.create({
    name,
    inclusive: false,
    // The groups BlockNote lets stand on blocks and in code. "annotation" is
    // its NON_FORMATTING_MARK_GROUP, which it does not export.
    group: `${BLOCK_LEVEL_SUGGESTION_GROUP} annotation`,
    addAttributes: () => ({ block: { default: false }, note: { default: null } }),
    renderHTML: ({ mark }) => [
      tag,
      {
        class: mark.attrs.block ? `${name} ${name}-block` : name,
        ...(mark.attrs.note ? { "data-note": mark.attrs.note, title: mark.attrs.note } : {}),
      },
      0,
    ],
    extendMarkSchema: (extension) => (extension.name === name ? { blocknoteIgnore: true } : {}),
  })

const INSERTED = "bn-inserted"
const DELETED = "bn-deleted"
const CHANGED = "bn-changed"
type Kind = typeof INSERTED | typeof DELETED

const mark = (node: Node, name: string, attrs: { block?: boolean; note?: string } = {}) =>
  node.mark(node.type.schema.marks[name].create(attrs).addToSet(node.marks))
const whole = (node: Node, kind: Kind) => mark(node, kind, { block: true })
const wholeKind = (node: Node): Kind | undefined =>
  node.marks.map((m) => m.type.name).find((name): name is Kind => name === INSERTED || name === DELETED)

// ---- Sequences ----

type Pair = [before: number | undefined, after: number | undefined]

/** The items two sequences share, in order: Myers' shortest edit script */
export function shared(a: string[], b: string[]): [number, number][] {
  let start = 0
  while (start < a.length && start < b.length && a[start] === b[start]) start++
  let endA = a.length
  let endB = b.length
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) {
    endA--
    endB--
  }
  const head = Array.from({ length: start }, (_, i): [number, number] => [i, i])
  const tail = Array.from({ length: a.length - endA }, (_, i): [number, number] => [endA + i, endB + i])
  const n = endA - start
  const m = endB - start
  if (!n || !m) return [...head, ...tail]

  // reach[d][k + d] is the furthest x on diagonal k after d edits
  const reach: Int32Array[] = []
  const at = (d: number, k: number) => (d < 0 || k < -d || k > d ? -1 : reach[d][k + d])
  const down = (d: number, k: number) => k === -d || (k !== d && at(d - 1, k - 1) < at(d - 1, k + 1))
  for (let d = 0; d <= Math.min(n + m, MAX_EDITS); d++) {
    reach.push(new Int32Array(2 * d + 1).fill(-1))
    for (let k = -d; k <= d; k += 2) {
      let x = d === 0 ? 0 : down(d, k) ? at(d - 1, k + 1) : at(d - 1, k - 1) + 1
      while (x < n && x - k < m && a[start + x] === b[start + x - k]) x++
      reach[d][k + d] = x
      if (x < n || x - k < m) continue
      const middle: [number, number][] = []
      for (let e = d, diagonal = k; e >= 0; e--) {
        const goesDown = e > 0 && down(e, diagonal)
        const from = e === 0 ? 0 : goesDown ? at(e - 1, diagonal + 1) : at(e - 1, diagonal - 1) + 1
        for (let i = at(e, diagonal) - 1; i >= from; i--) middle.push([start + i, start + i - diagonal])
        diagonal += goesDown ? 1 : -1
      }
      return [...head, ...middle.reverse(), ...tail]
    }
  }
  return [...head, ...tail]
}

/** Fills the gaps between shared items with `gap`, which pairs what is left on each side */
function fillGaps(anchors: [number, number][], n: number, m: number, gap: (a: number[], b: number[]) => Pair[]): Pair[] {
  const out: Pair[] = []
  const range = (from: number, to: number) => Array.from({ length: to - from }, (_, i) => from + i)
  let i = 0
  let j = 0
  for (const [x, y] of [...anchors, [n, m] as [number, number]]) {
    out.push(...gap(range(i, x), range(j, y)))
    if (x < n && y < m) out.push([x, y])
    i = x + 1
    j = y + 1
  }
  return out
}

/** Pairs items in order so that the pairs share as much text as possible */
function pairSimilar(a: number[], b: number[], similarity: (i: number, j: number) => number): Pair[] {
  const best = a.length * b.length > MAX_PAIRS ? undefined : a.map(() => new Float64Array(b.length + 1))
  const kept: Pair[] = []
  if (best) {
    best.push(new Float64Array(b.length + 1))
    const scores = a.map((i) => Float64Array.from(b, (j) => similarity(i, j)))
    for (let i = a.length - 1; i >= 0; i--)
      for (let j = b.length - 1; j >= 0; j--)
        best[i][j] = Math.max(best[i + 1][j], best[i][j + 1], scores[i][j] >= SAME_BLOCK ? best[i + 1][j + 1] + scores[i][j] : 0)
    for (let i = 0, j = 0; i < a.length && j < b.length; ) {
      if (best[i][j] === best[i + 1][j]) i++
      else if (best[i][j] === best[i][j + 1]) j++
      else kept.push([i++, j++])
    }
  }
  // What was removed stands before what was added in its place
  return fillGaps(kept as [number, number][], a.length, b.length, (x, y) => [
    ...x.map((i): Pair => [i, undefined]),
    ...y.map((j): Pair => [undefined, j]),
  ]).map(([i, j]) => [i === undefined ? undefined : a[i], j === undefined ? undefined : b[j]])
}

// ---- Words ----

// A word keeps what joins it (`WL-REQ-12`, `don't`, `0.5`). Scripts written
// without spaces go by character.
const WORDS =
  /\n|[^\S\n]+|[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Thai}]|[\p{L}\p{M}\p{N}_]+(?:['’.\-/#:][\p{L}\p{M}\p{N}_]+)*|[^]/gu
const HAS_WORD = /[\p{L}\p{N}]/u

/** Each word of a text and the letters it adds up to */
function wordWeights(text: string) {
  const words = new Map<string, number>()
  let total = 0
  for (const [word] of text.toLowerCase().matchAll(WORDS)) {
    if (!HAS_WORD.test(word)) continue
    words.set(word, (words.get(word) ?? 0) + word.length)
    total += word.length
  }
  return { words, total }
}

/** The share of two texts' letters that stand in words both have */
function textSimilarity(a: ReturnType<typeof wordWeights>, b: ReturnType<typeof wordWeights>) {
  if (!a.total || !b.total) return a.total === b.total ? 1 : 0
  let both = 0
  for (const [word, weight] of a.words) both += Math.min(weight, b.words.get(word) ?? 0)
  return (2 * both) / (a.total + b.total)
}

type Token = { key: string; node: Node }

function tokens(content: Fragment): Token[] {
  const out: Token[] = []
  content.forEach((node) => {
    if (!node.isText) out.push({ key: `\0${JSON.stringify(node)}`, node })
    else for (const m of node.text!.matchAll(WORDS)) out.push({ key: m[0], node: node.cut(m.index, m.index + m[0].length) })
  })
  return out
}

type Hunk = { same: boolean; before: Token[]; after: Token[] }
const length = (list: Token[]) => list.reduce((sum, t) => sum + (HAS_WORD.test(t.key) ? t.key.length : 0), 0)

function hunks(before: Token[], after: Token[]): Hunk[] {
  const out: Hunk[] = []
  const add = (same: boolean, a: Token[], b: Token[]) => {
    const last = out.at(-1)
    if (last?.same === same) {
      last.before.push(...a)
      last.after.push(...b)
    } else out.push({ same, before: a, after: b })
  }
  let i = 0
  let j = 0
  for (const [x, y] of [...shared(before.map((t) => t.key), after.map((t) => t.key)), [before.length, after.length]]) {
    if (x > i || y > j) add(false, before.slice(i, x), after.slice(j, y))
    if (x < before.length) add(true, [before[x]], [after[y]])
    i = x + 1
    j = y + 1
  }
  // A small word or a comma both share between two changes breaks one rewording
  // into fragments: count it as part of the change. Line breaks stay, since
  // they carry the layout of code.
  const size = (h: Hunk) => Math.max(length(h.before), length(h.after))
  for (let h = 1; h < out.length - 1; ) {
    const { same, before: a, after: b } = out[h]
    if (!same || a.some((t) => t.key === "\n") || length(a) > Math.min(SMALL_WORD, size(out[h - 1]), size(out[h + 1]))) {
      h++
      continue
    }
    const [left, , right] = out.splice(h - 1, 3)
    out.splice(h - 1, 0, { same: false, before: [...left.before, ...a, ...right.before], after: [...left.after, ...b, ...right.after] })
    h = Math.max(1, h - 2)
  }
  return out
}

const linkOf = (node: Node) => node.marks.find((m) => m.type.name === "link")?.attrs.href

function mergeInline(before: Fragment, after: Fragment): Fragment {
  const nodes = hunks(tokens(before), tokens(after)).flatMap((h) =>
    h.same
      ? h.after.map(({ node }, i) => {
          const old = h.before[i].node
          if (Mark.sameSet(old.marks, node.marks)) return node
          return mark(node, CHANGED, { note: linkOf(old) === linkOf(node) ? "Formatting changed" : "Link changed" })
        })
      : [...h.before.map((t) => mark(t.node, DELETED)), ...h.after.map((t) => mark(t.node, INSERTED))],
  )
  return Fragment.fromArray(nodes)
}

// ---- Blocks ----

/** What a block's properties were, when a reader sees the difference */
function noteOf(before: Node, after: Node): string | undefined {
  const old = before.attrs
  const differs = (name: string) => old[name] !== after.attrs[name]
  switch (after.type.name) {
    case "heading":
      return differs("level") ? `Was a level ${old.level} heading` : undefined
    case "checkListItem":
      return differs("checked") ? `Was ${old.checked ? "ticked" : "not ticked"}` : undefined
    case "callout":
      return differs("kind") ? `Was marked ${old.kind}` : undefined
    case "codeBlock":
      return differs("language") ? `Language was ${old.language || "not set"}` : undefined
    case "numberedListItem":
      return differs("start") ? `Numbering started at ${old.start ?? 1}` : undefined
  }
}

const children = (node: Node | null | undefined) => (node ? [...node.content.content] : [])
// A block's id is new in every load, so it tells nothing apart
const keyOf = (node: Node) => JSON.stringify(node, (name, value) => (name === "id" ? undefined : value))

const NUMBERED_HTML = /^\s*<ol(?: start="(\d+)")?>/
/** The number of a numbered item the server drew, such as one that holds a key press */
const drawnNumber = (html: unknown) => {
  const list = NUMBERED_HTML.exec(String(html ?? ""))
  return list ? Number(list[1] ?? 1) : undefined
}

/** Blocks whose numbered items start anew only where a list does, so an item that got another number is the same item */
function withoutStarts(blocks: Blocks): Blocks {
  return blocks.map((block, i) => {
    const before = blocks[i - 1]
    const props = { ...block.props } as Record<string, unknown>
    if (block.type === "numberedListItem" && (before?.type === "numberedListItem" || drawnNumber((before?.props as Record<string, unknown>)?.html))) delete props.start
    return { ...block, props, ...(block.children ? { children: withoutStarts(block.children as Blocks) } : {}) } as Blocks[number]
  })
}

const plain = (text: string | null) => (text ?? "").replace(/\s+/g, "")
const textIn = (blocks: Node[]) => blocks.map((block) => block.textContent).join("")

/** What the server drew for Markdown the editor has no block for, as blocks: undefined when they do not hold all its text */
function drawnBlocks(html: string, schema: Schema, editor: Editor): Node[] | undefined {
  const blocks = editor.tryParseHTMLToBlocks(html).map((block) => blockToNode(block as never, schema))
  const page = new DOMParser().parseFromString(html, "text/html").body.textContent
  return blocks.length && plain(textIn(blocks)) === plain(page) ? blocks : undefined
}

/** Two versions of such Markdown. A change that words cannot show stands as the old one and the new one. */
function mergeSource(before: Node, after: Node, editor: Editor): Node[] {
  const html = String(after.firstChild!.attrs.html)
  // An item's number is counted, so it is no change of the item
  const old = String(before.firstChild!.attrs.html).replace(NUMBERED_HTML, NUMBERED_HTML.exec(html)?.[0] ?? "$&")
  if (old === html) return [after]
  const [oldBlocks, blocks] = [old, html].map((one) => drawnBlocks(one, after.type.schema, editor))
  if (oldBlocks && blocks) {
    const single = oldBlocks.length === 1 && blocks.length === 1 && oldBlocks[0].firstChild!.type === blocks[0].firstChild!.type
    const merged = single ? mergeBlock(oldBlocks[0], blocks[0], editor) : mergeBlocks(oldBlocks, blocks, editor)
    if (merged.some(isChanged)) return merged
  }
  return [whole(before, DELETED), whole(after, INSERTED)]
}

const textOf = (block: Node) => {
  const content = block.firstChild!
  // Cells need a space between them, or two make one word
  return content.type.name === "source" ? (content.attrs.markdown as string) : content.textBetween(0, content.content.size, " ", " ")
}

function mergeBlocks(before: Node[], after: Node[], editor: Editor): Node[] {
  const weights = [before, after].map((side) => side.map((block) => wordWeights(textOf(block))))
  const similarity = (i: number, j: number) => {
    const [a, b] = [before[i].firstChild!, after[j].firstChild!]
    if (a.type !== b.type) return 0
    // An image is its address: another one is another image
    if (a.isLeaf && a.type.name !== "source") return a.eq(b) ? 1 : 0
    return textSimilarity(weights[0][i], weights[1][j])
  }
  return fillGaps(shared(before.map(keyOf), after.map(keyOf)), before.length, after.length, (a, b) => pairSimilar(a, b, similarity)).flatMap(([i, j]) =>
    i === undefined ? whole(after[j!], INSERTED) : j === undefined ? whole(before[i], DELETED) : mergeBlock(before[i], after[j], editor),
  )
}

function mergeBlock(before: Node, after: Node, editor: Editor): Node[] {
  if (keyOf(before) === keyOf(after)) return [after]
  const { schema } = after.type
  const [old, content] = [before.firstChild!, after.firstChild!]
  if (content.type.name === "source" && old.attrs.html && content.attrs.html) return mergeSource(before, after, editor)
  let merged = content
  if (content.type.name === "table") merged = mergeTable(old, content)
  // Markdown the page leaves out, such as a comment, shows there as it is written
  else if (content.type.name === "source" && old.attrs.markdown !== content.attrs.markdown)
    merged = schema.nodes.codeBlock.create({ language: "markdown" }, mergeInline(...([old, content].map((n) => Fragment.from(schema.text(n.attrs.markdown))) as [Fragment, Fragment])))
  else if (content.inlineContent) merged = content.copy(mergeInline(old.content, content.content))
  const note = noteOf(old, content)
  if (note) merged = mark(merged, CHANGED, { block: true, note })
  const nested = mergeBlocks(children(before.maybeChild(1)), children(after.maybeChild(1)), editor)
  return [after.copy(Fragment.fromArray(nested.length ? [merged, schema.nodes.blockGroup.create(null, nested)] : [merged]))]
}

// ---- Tables ----

// The change marks go on what a cell holds: an element between a table and its
// rows would hide them from a screen reader.
const wholeCell = (cell: Node, kind: Kind) => cell.copy(Fragment.fromArray(children(cell).map((p) => whole(p, kind))))

function mergeCell(before: Node, after: Node): Node {
  if (before.childCount !== 1 || after.childCount !== 1)
    return after.copy(Fragment.fromArray([...children(wholeCell(before, DELETED)), ...children(wholeCell(after, INSERTED))]))
  return after.copy(Fragment.from(after.firstChild!.copy(mergeInline(before.firstChild!.content, after.firstChild!.content))))
}

function mergeTable(before: Node, after: Node): Node {
  const [oldRows, rows] = [children(before), children(after)]
  const header = (row?: Node) => children(row).map((cell) => cell.textContent)
  const [oldHeader, newHeader] = [header(oldRows[0]), header(rows[0])]
  // Columns pair by their headings, and in order where those changed
  const inOrder = (a: number[], b: number[]) => Array.from({ length: Math.max(a.length, b.length) }, (_, i): Pair => [a[i], b[i]])
  const sameWidth = oldHeader.length === newHeader.length
  const columns = fillGaps(sameWidth ? [] : shared(oldHeader, newHeader), oldHeader.length, newHeader.length, inOrder)

  const weights = [oldRows, rows].map((side) => side.map((row) => wordWeights(row.textBetween(0, row.content.size, " "))))
  // The heading row is the heading row, whatever it says
  const body = fillGaps(shared(oldRows.slice(1).map(keyOf), rows.slice(1).map(keyOf)), oldRows.length - 1, rows.length - 1, (a, b) =>
    pairSimilar(a, b, (i, j) => textSimilarity(weights[0][i + 1], weights[1][j + 1])),
  ).map(([i, j]): Pair => [i === undefined ? i : i + 1, j === undefined ? j : j + 1])

  const merged = [[0, 0] as Pair, ...body].map(([i, j]) => {
    const [oldRow, row] = [i === undefined ? undefined : oldRows[i], j === undefined ? undefined : rows[j]]
    const cells = columns.map(([x, y]) => {
      const old = x === undefined ? null : oldRow?.maybeChild(x)
      const cell = y === undefined ? null : row?.maybeChild(y)
      if (old && cell) return mergeCell(old, cell)
      if (old) return wholeCell(old, DELETED)
      if (cell) return wholeCell(cell, INSERTED)
      // A removed row under an added column, or the other way round
      return after.type.schema.nodes[i === 0 ? "tableHeader" : "tableCell"].createAndFill()!
    })
    return (row ?? oldRow!).copy(Fragment.fromArray(cells))
  })
  return after.copy(Fragment.fromArray(merged))
}

// ---- Sections ----

/** A heading of a changed body with the text up to the next heading. `id` is the heading's on the page. */
export type SectionChange = {
  id: string
  heading: string
  /** "number": nothing but the heading's own number, because a section before it came or went */
  change?: "added" | "removed" | "changed" | "number"
}
type Stretch = Omit<SectionChange, "id"> & { from: number; to: number }

const headingOf = (block: Node) => {
  const content = block.firstChild!
  return content.type.name === "heading" && content.attrs.level > 1 ? content : undefined
}
const hasMark = (node: Node) => node.marks.some((m) => m.type.name.startsWith("bn-"))
function isChanged(block: Node) {
  let changed = hasMark(block)
  block.descendants((node) => void (changed ||= hasMark(node)))
  return changed
}
/** A heading as one side has it: without what the other side alone says */
function sideOf(heading: Node, other: Kind) {
  let text = ""
  heading.descendants((node) => void (node.isText && !node.marks.some((m) => m.type.name === other) && (text += node.text)))
  return text.trim()
}
const withoutNumber = (heading: string) => heading.replace(/^\d+(\.\d+)*\.?\s+/, "")

/** Cuts compared blocks at their headings. What stands above the first one is a stretch with no heading. */
function stretches(blocks: Node[]): Stretch[] {
  const out: Stretch[] = []
  blocks.forEach((block, i) => {
    if (!i || headingOf(block)) out.push({ from: i, to: i, heading: "" })
    out[out.length - 1].to = i + 1
  })
  // A heading worded anew stands as a removed and an added one over the same text
  for (let i = 1; i < out.length; i++) {
    const [old, now] = [out[i - 1], out[i]]
    const text = blocks.slice(now.from + 1, now.to)
    if (old.to - old.from > 1 || !headingOf(blocks[old.from]) || wholeKind(blocks[old.from]) !== DELETED) continue
    if (wholeKind(blocks[now.from]) !== INSERTED || !text.some((block) => wholeKind(block) !== INSERTED)) continue
    out.splice(i - 1, 2, { from: old.from, to: now.to, heading: "" })
  }
  return out.map((stretch) => {
    const own = blocks.slice(stretch.from, stretch.to)
    const headings = own.flatMap((block) => headingOf(block) ?? [])
    const heading = headings.at(-1)
    const kinds = new Set(own.map(wholeKind))
    const number = () =>
      heading && !hasMark(heading) && !own.slice(1).some(isChanged) && withoutNumber(sideOf(heading, INSERTED)) === withoutNumber(sideOf(heading, DELETED))
    return {
      ...stretch,
      heading: heading ? sideOf(heading, wholeKind(own[0]) === DELETED && headings.length === 1 ? INSERTED : DELETED) : "",
      change: !own.some(isChanged)
        ? undefined
        : heading && kinds.size === 1 && kinds.has(INSERTED)
          ? "added"
          : heading && kinds.size === 1 && kinds.has(DELETED)
            ? "removed"
            : number()
              ? "number"
              : "changed",
    }
  })
}

/** Gives each heading an id of its own: a removed section may have had the anchor another one has now */
function withIds(blocks: Node[]): Node[] {
  const taken = new Set(blocks.flatMap((block) => (wholeKind(block) !== DELETED && headingOf(block)?.attrs.anchor) || []))
  return blocks.map((block, i) => {
    const heading = headingOf(block)
    if (!heading || (heading.attrs.anchor && wholeKind(block) !== DELETED)) return block
    const anchor = heading.attrs.anchor && !taken.has(heading.attrs.anchor) ? heading.attrs.anchor : `heading-${i}`
    return block.copy(block.content.replaceChild(0, heading.type.create({ ...heading.attrs, anchor }, heading.content, heading.marks)))
  })
}

// ---- Rules ----

/** A rule in a compared text: `/<ref>#…` links reach it by `id`, and `edit` is where its text is changed */
export type ComparedRule = { ref: string; id: string; edit?: string }

/** The rule of each heading that names one, by the heading's place. A rule removed here and added there is at the new place. */
function ruleHeadings(blocks: Node[], rules: ComparedRule[]) {
  const out = new Map<number, ComparedRule & { removed: boolean }>()
  if (!rules.length) return out
  const taken = new Set<string>()
  const removed = (i: number) => wholeKind(blocks[i]) === DELETED
  for (const old of [false, true]) {
    blocks.forEach((block, i) => {
      const heading = headingOf(block)
      if (!heading || removed(i) !== old) return
      const text = sideOf(heading, old ? INSERTED : DELETED)
      const rule = rules.find(({ ref }) => text.endsWith(`(${ref})`))
      if (!rule || taken.has(rule.id)) return
      taken.add(rule.id)
      out.set(i, { ...rule, removed: old })
    })
  }
  return out
}

function editLink({ ref, edit }: ComparedRule) {
  const link = document.createElement("a")
  link.href = edit!
  link.className = "bn-edit-rule"
  link.contentEditable = "false"
  link.textContent = "Edit"
  link.ariaLabel = `Edit ${ref}`
  return link
}

// ---- Numbering ----

/**
 * Numbers list items as each version numbers them, where BlockNote would count
 * removed ones in, names the blocks of the sections that did not change, and
 * gives a rule's heading its id and its Edit link.
 */
function decorate(doc: Node, rules: ComparedRule[]): DecorationSet {
  const out: Decoration[] = []
  const blocks = children(doc.firstChild)
  const headings = ruleHeadings(blocks, rules)
  const same = new Set(stretches(blocks).flatMap(({ from, to, change }) => (change && change !== "number" ? [] : Array.from({ length: to - from }, (_, i) => from + i))))
  doc.firstChild?.forEach((block, offset, i) => {
    const from = 1 + offset
    const rule = headings.get(i)
    if (same.has(i) || rule) out.push(Decoration.node(from, from + block.nodeSize, { class: same.has(i) ? "bn-unchanged" : undefined, id: rule?.id }))
    // Under the heading, where the page's plain text has it
    if (rule?.edit && !rule.removed) out.push(Decoration.widget(from + 1 + block.firstChild!.nodeSize, () => editLink(rule), { key: rule.id, side: -1 }))
  })
  doc.descendants((group, groupPos) => {
    if (group.type.name !== "blockGroup") return !group.isTextblock
    let old = 0
    let now = 0
    group.forEach((block, offset) => {
      const kind = wholeKind(block)
      const item = block.firstChild!
      // The server has counted the item it drew, in the version it is from
      const drawn = drawnNumber(item.attrs.html)
      const next = (n: number, own: boolean) => (drawn ? (own || !n ? drawn : n + 1) : item.type.name === "numberedListItem" ? (n || (item.attrs.start ?? 1) - 1) + 1 : 0)
      if (kind !== INSERTED) old = next(old, kind === DELETED)
      if (kind !== DELETED) now = next(now, true)
      if (item.type.name !== "numberedListItem") return
      const from = groupPos + 1 + offset + 1
      out.push(Decoration.node(from, from + item.nodeSize, { "data-number": String(kind === DELETED ? old : now) }))
    })
    return true
  })
  return DecorationSet.create(doc, out)
}

function decorations(rules: ComparedRule[]) {
  const plugin: Plugin<DecorationSet> = new Plugin<DecorationSet>({
    state: { init: (_, state) => decorate(state.doc, rules), apply: (tr, set) => (tr.docChanged ? decorate(tr.doc, rules) : set) },
    props: { decorations: (state) => plugin.getState(state) },
  })
  return plugin
}

// ---- The editor ----

const extension = (rules: ComparedRule[], colours: Plugin) => () => ({
  key: "bodyChanges",
  tiptapExtensions: [changeMark(INSERTED, "ins"), changeMark(DELETED, "del"), changeMark(CHANGED, "span")],
  prosemirrorPlugins: [decorations(rules), colours],
})

/**
 * A read-only editor showing what turned `before` into `after`. `same` is
 * whether a reader would see no difference. `sections` is every heading below
 * the title in order, after a first one with no id for the text above them.
 * `rules` are the ones the text shows, each found by the ref in its heading.
 */
export function createChangesEditor(before: Blocks, after: Blocks, rules: ComparedRule[] = []): { editor: ViewEditor; same: boolean; sections: SectionChange[] } {
  const editor = BlockNoteEditor.create({ ...viewOptions, extensions: [extension(rules, codeColours(before, after))] })
  const schema: Schema = editor.pmSchema
  const nodes = (blocks: Blocks) => withoutStarts(blocks).map((block) => blockToNode(block as never, schema))
  const merged = withIds(mergeBlocks(nodes(before), nodes(after), editor))
  if (merged.length) editor.transact((tr) => tr.replaceWith(0, tr.doc.content.size, schema.nodes.blockGroup.create(null, merged)))
  const sections = stretches(merged).map(({ to, from, heading, change }) => {
    const id: string = merged.slice(from, to).flatMap((block) => headingOf(block)?.attrs.anchor ?? []).at(-1) ?? ""
    return { id, heading, change }
  })
  return { editor: editor as unknown as ViewEditor, same: !sections.some((section) => section.change), sections }
}
