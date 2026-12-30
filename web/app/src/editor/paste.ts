import type { BlockNoteEditor, BlockNoteEditorOptions } from "@blocknote/core"
import { blockToNode, markdownToHTML } from "@blocknote/core"
import { type EditorState, Selection, type Transaction } from "prosemirror-state"
import * as pmView from "prosemirror-view"
import type { EditorView } from "prosemirror-view"
import { toast } from "sonner"
import { clearSelected, crossesCells } from "./cells"
import { codeLanguage, flatten, htmlToBlocks, type Reading } from "./html-blocks"
import { lineBelowBlock } from "./typing"

// Pastes and drops. All text on the clipboard ends up in the body, in order
// and in blocks that Markdown can store. BlockNote's own reading of a paste
// drops what it does not know (a pasted `<ref>`, a table row longer than its
// header), so this has its own. What a paste would give is compared with the
// clipboard before it goes in: when text is missing, it goes in as plain text.

export type Styles = Partial<Record<"bold" | "italic" | "strike" | "code", true>>
export type Run = { type: "text"; text: string; styles: Styles }
export type Inline = Run | { type: "link"; href: string; content: Run[] }
export interface Block {
  type: string
  props?: Record<string, unknown>
  content?: Inline[] | { type: "tableContent"; headerRows: number; rows: { cells: Inline[][] }[] }
  children?: Block[]
}

type AnyEditor = BlockNoteEditor<any, any, any>
type PMNode = EditorState["doc"]

// Any address may be a link, also one BlockNote does not know the scheme of,
// but not one that runs a script
export const isValidLink = (href: string) => !/^[^a-z]*(?:javascript|vbscript|data):/i.test(href)

export const pasteHandler: NonNullable<BlockNoteEditorOptions<any, any, any>["pasteHandler"]> = ({ event, editor }) => {
  if (event.clipboardData) insert(editor, event.clipboardData)
  return true
}

/** Puts the clipboard's content, or what is dropped, in place of the selection */
export function insert(editor: AnyEditor, data: DataTransfer) {
  const text = cleaned(data.getData("text/plain"))
  const html = data.getData("text/html")
  const own = data.getData("blocknote/html")
  lineBelowBlock(editor.prosemirrorView!)
  if (crossesCells(editor.prosemirrorState)) editor.prosemirrorView!.dispatch(clearSelected(editor.prosemirrorState))
  const state = editor.prosemirrorState
  const { $from, $to } = state.selection
  if ($from.parent.type.spec.code && $from.sameParent($to)) {
    const code = text || cleaned(new DOMParser().parseFromString(html, "text/html").body.textContent)
    if (code) return put(editor, state.tr.insertText(code))
    return nothing(data)
  }
  if (own && pasteOwn(editor, own)) return
  const reading = read(data, text, html)
  const [only, second] = reading.blocks
  if (!second && isLine(only, text)) {
    // In the style of the text it goes into, and with the spaces around it
    put(editor, state.tr.insertText(text.replace(/\n+$/, "")))
  } else if (!second && only?.type === "table" && isInCell(state) && pasteCells(editor, only)) {
    return
  } else if (only) {
    const tr = replaceSelection(state, editor, reading.blocks)
    // The last resort writes the text itself: it can't lose any
    put(editor, holds(state, tr, reading.blocks) ? tr : state.tr.insertText(textOf(reading.blocks)))
  } else if (/\S/.test(text)) {
    put(editor, state.tr.insertText(text))
  } else if (!reading.left) {
    return nothing(data)
  }
  if (reading.left) toast.error(leftOut(reading.left))
}

/** Whether a paste is no more than one line of plain text */
const isLine = (block: Block | undefined, text: string) =>
  block?.type === "paragraph" && Array.isArray(block.content) && block.content.every((c) => c.type === "text" && !Object.keys(c.styles).length) && textOf([block]) === text.trim()

const put = (editor: AnyEditor, tr: Transaction) => editor.prosemirrorView!.dispatch(tr.scrollIntoView().setMeta("paste", true).setMeta("uiEvent", "paste"))

const leftOut = (n: number) =>
  n === 1
    ? "A picture was left out: it is not on the web. Put it online, then add an image with its address."
    : `${n} pictures were left out: they are not on the web. Put them online, then add images with their addresses.`

function nothing(data: DataTransfer) {
  if (data.types.includes("Files")) toast.error("Files can't be pasted here. Put the file online, then add an image or a link with its address.")
  else if (data.types.length) toast.error("Nothing was pasted: the clipboard holds no text.")
}

// oxlint-disable-next-line no-control-regex
const CONTROLS = /[\0-\x08\x0e-\x1f\x7f]/g
/** Text with one kind of line end, and without characters that show as nothing and no Markdown file holds */
const cleaned = (text: string) =>
  text
    .replace(/\p{Surrogate}/gu, "\uFFFD")
    .replace(/\r\n|[\r\v\f\u2028\u2029]/g, "\n")
    .replace(CONTROLS, "")

// ── Reading ────────────────────────────────────────────────────────────────

function read(data: DataTransfer, text: string, html: string): Reading {
  const mode = vscodeMode(data)
  if (mode && !/^(?:markdown|plaintext|quarto)$/.test(mode) && text) {
    return { blocks: [{ type: "codeBlock", props: { language: codeLanguage(mode) }, content: [plain(text.replace(/\n$/, ""))] }], left: 0 }
  }
  const markdown = data.getData("text/markdown")
  if (markdown) return readMarkdown(cleaned(markdown))
  // The HTML of a text with no more than its look, as an editor copies it
  if (html && !mode && (!text || HAS_MEANING.test(html) || !isMarkdown(text))) {
    const reading = htmlToBlocks(html.replace(CONTROLS, ""), { isValidLink })
    // Some apps write HTML that says less than their text
    if (reading.blocks.length && (!text || words(textOf(reading.blocks)).length * 2 >= words(text).length)) return reading
    if (!text) return reading
  }
  return isMarkdown(text) ? readMarkdown(text) : readText(text)
}

const HAS_MEANING = /<(?:h[1-6]|ul|ol|table|strong|em|b|i|a|code|blockquote|img|s|del)[\s>]/i

function vscodeMode(data: DataTransfer): string | undefined {
  try {
    return JSON.parse(data.getData("vscode-editor-data") || "{}").mode
  } catch {
    return undefined
  }
}

const plain = (text: string): Run => ({ type: "text", text, styles: {} })

/** A paragraph for each line */
function readText(text: string): Reading {
  const lines = text.split("\n").filter((line) => /[^ \t]/.test(line))
  return { blocks: lines.map((line) => ({ type: "paragraph", content: [plain(line)] })), left: 0 }
}

const MARKDOWN = [
  // A heading with a blank line after it: "# x" alone may be a shell comment
  /(?:^|\n) {0,3}#{1,6} +\S[^\n]*\n\s*\n\s*\S/,
  /^#{1,6} +\S[^\n]*\s*$/,
  /(?:^|\n) {0,3}(```|~~~)[^\n`]*\n(?:[\s\S]*\n)? {0,3}\1/,
  /(?:^|\n)\s{0,5}[-*+] \S[^\n]*\n\s*[-*+] \S/,
  /(?:^|\n)\s{0,5}\d+[.)] \S[^\n]*\n\s*\d+[.)] \S/,
  /(?:^|\n)\s*[-*+] \[[ xX]\] \S/,
  /(?:^|\n) {0,3}> \S/,
  /(?:^|\n)\s*\|?(?:\s*:?-{2,}:?\s*\|)+(?:\s*:?-{2,}:?\s*)?(?:\n|$)/,
  /\[[^\]\n]+\]\((?:https?:\/\/|\/|#|mailto:)[^\s)]+\)/,
  /<https?:\/\/[^\s<>]+>/,
  /(?:^|[\s(])\*\*[^\s*](?:[^\n]*?[^\s*])?\*\*(?!\w)/,
  /(?:^|[\s(])~~[^\s~](?:[^\n]*?[^\s~])?~~(?!\w)/,
  /(?:^|[\s(])`[^`\n]+`(?!\w)/,
]
const isMarkdown = (text: string) => MARKDOWN.some((rule) => rule.test(text))

// A `<` that opens a tag, comment or declaration, not `<https://…>`,
// `<a@b.c>` or a link's `(<destination>)`
const TAG_OPEN = /(?<!\]\()<(?=[a-z/!?])(?![a-z][a-z0-9+.-]+:|[^\s<>@]+@[^\s<>]+>)/gi
// A star between two letters or digits, `5*3*2`, that is more likely itself
const INNER_STAR = /(?<=[\p{L}\p{N}])\*(?=[\p{L}\p{N}])/gu

/** Markdown as blocks. A part of it that BlockNote's reading loses text of stays as written. */
function readMarkdown(text: string): Reading {
  const whole = convertMarkdown(text)
  if (whole) return whole
  const parts = partsOf(text).map((part) => convertMarkdown(part) ?? readText(part))
  return { blocks: parts.flatMap((p) => p.blocks), left: 0 }
}

/** Splits Markdown where a blank line ends all blocks */
function partsOf(text: string): string[] {
  const parts: string[] = [""]
  let fence = ""
  let blank = false
  for (const line of text.split("\n")) {
    const mark = /^ {0,3}(`{3,}|~{3,})/.exec(line)?.[1] ?? ""
    if (blank && !fence && /^\S/.test(line)) parts.push("")
    if (fence ? mark.startsWith(fence) : mark) fence = fence ? "" : mark
    blank = !line.trim()
    parts[parts.length - 1] += `${line}\n`
  }
  return parts
}

function convertMarkdown(text: string): Reading | null {
  // Private-use characters, which no Markdown rule reads, stand for characters it would
  const [lt, star] = unused(text, 2)
  const html = markdownToHTML(text.replace(TAG_OPEN, lt).replace(INNER_STAR, star))
  const reading = htmlToBlocks(html.replaceAll(lt, "&lt;").replaceAll(star, "*"), { spaces: true, isValidLink })
  return reading.left || !reading.blocks.length || losesText(text, reading.blocks) ? null : reading
}

function unused(text: string, count: number): string[] {
  const found: string[] = []
  for (let c = 0xe000; found.length < count; c++) if (!text.includes(String.fromCharCode(c))) found.push(String.fromCharCode(c))
  return found
}

// Words, and signs that are never Markdown's own
const words = (text: string) => text.match(/[\p{L}\p{M}\p{N}]+|[^\p{L}\p{M}\p{N}\s\p{P}]|[$%&@;,'/?^“”‘’«»…–—]/gu) ?? []

/** Whether something in the Markdown is not in its blocks, but for the numbers of list items */
function losesText(markdown: string, blocks: Block[]) {
  const have = words(source(blocks))
  let at = 0
  for (const line of markdown.split("\n")) {
    // The number and the box of a list item show as such
    const item = /^[\s>*+-]*(?:\d+[.)]\s+)?(?:\[[ xX]\]\s)?/.exec(line)![0]
    const rest = words(line.slice(item.length))
    const isItem = rest[0] === have[at] || words(item)[0] !== have[at]
    for (const word of isItem ? rest : words(line)) {
      if (word === have[at]) at++
      else if (!/^[|`~<>=+]$/.test(word)) return true
    }
  }
  return false
}

/** The blocks' text with what Markdown writes beside it: addresses and code languages */
function source(blocks: Block[]): string {
  const inline = (content: Inline[]) =>
    content
      .map((c) => {
        if (c.type === "text") return c.text
        const text = c.content.map((r) => r.text).join("")
        return [text, `http://${text}`, `mailto:${text}`].includes(c.href) ? text : `${text} ${c.href} `
      })
      .join("")
  return blocks
    .map((b) => {
      const { language, caption, url, markdown } = (b.props ?? {}) as Record<string, string>
      const text = Array.isArray(b.content) ? inline(b.content) : (b.content?.rows.map((r) => r.cells.map(inline).join("\n")).join("\n") ?? "")
      return [language === "text" ? "" : language, text, caption, url, markdown, source(b.children ?? [])].filter(Boolean).join("\n")
    })
    .join("\n")
}

// ── Writing ────────────────────────────────────────────────────────────────

/** The transaction that `write` would dispatch, to look at before it goes in */
function caught(view: EditorView, write: () => void): Transaction | undefined {
  const { dispatch } = view
  let tr: Transaction | undefined
  view.dispatch = (made) => {
    tr = made
  }
  try {
    write()
  } finally {
    view.dispatch = dispatch
  }
  return tr
}

/** Cells pasted into a table's cells go side by side, as in a spreadsheet, where they overwrite no text */
function pasteCells(editor: AnyEditor, table: Block): boolean {
  const view = editor.prosemirrorView!
  const { state } = view
  const { schema, tr: kept } = state
  const doc = schema.topNodeType.create(null, schema.nodes.blockGroup.create(null, blockToNode(table as never, editor.pmSchema)))
  const slice = doc.slice(2, doc.content.size - 2)
  const event = new ClipboardEvent("paste")
  const tr = caught(view, () => void view.someProp("handlePaste", (handle) => handle(view, event, slice)))
  const sorted = (text: string) => [...text].toSorted().join("")
  const want = letters(kept.deleteSelection().doc) + textOf([table]).replace(/\s/g, "")
  if (!tr?.docChanged || sorted(letters(tr.doc)) !== sorted(want)) return false
  put(editor, tr)
  return true
}

/** What another place in a body was copied as. False when it can't go in whole. */
function pasteOwn(editor: AnyEditor, html: string): boolean {
  const view = editor.prosemirrorView!
  const { state } = view
  if (isTextInCell(state)) {
    // As cells, it would take the place of the text that is there
    const line = onlyLine(view, html)
    if (line) put(editor, state.tr.replaceWith(state.selection.from, state.selection.to, line))
    return !!line
  }
  const tr = caught(view, () => view.pasteHTML(html))
  if (!tr?.docChanged) return false
  const { from, to } = state.selection
  const after = letters(state.apply(tr).doc)
  const before = letters(state.doc, 0, from)
  const rest = letters(state.doc, to)
  if (after.length < before.length + rest.length || !after.startsWith(before) || !after.endsWith(rest)) return false
  view.dispatch(tr)
  return true
}

/** Whether the cursor or selected text is in one cell, and no whole cells are selected */
const isTextInCell = ({ selection }: EditorState) => selection.$from.parent.type.name === "tableParagraph" && !("$anchorCell" in selection)

// ProseMirror exports its reading of a paste, but not its type
const { __parseFromClipboard: parseFromClipboard } = pmView as unknown as {
  __parseFromClipboard: (view: EditorView, text: string, html: string, plain: boolean, $at: Selection["$from"]) => { content: PMNode["content"] } | null
}

/** The copied text, when it is from one block */
function onlyLine(view: EditorView, html: string): PMNode["content"] | undefined {
  const content = parseFromClipboard(view, "", html, false, view.state.selection.$from)?.content
  let inside = content
  while (inside?.childCount === 1 && !inside.firstChild!.isInline && !inside.firstChild!.isAtom) inside = inside.firstChild!.content
  return inside?.firstChild?.isInline ? inside : undefined
}

const isInCell = ({ selection }: EditorState) => selection.$from.parent.type.name === "tableParagraph" || "$anchorCell" in selection

/** The transaction that puts blocks in place of the selection */
function replaceSelection(state: EditorState, editor: AnyEditor, blocks: Block[]): Transaction {
  const { schema, selection } = state
  const inCell = isInCell(state)
  const list = inCell ? [{ type: "paragraph", content: flatten(blocks) }] : blocks
  const nodes = list.map((b) => blockToNode(b as never, editor.pmSchema))
  const group = schema.nodes.blockGroup.create(null, nodes)
  const isParagraph = (b: Block) => b.type === "paragraph" && !b.children?.length
  const opens = isParagraph(list[0])
  const tr = state.tr
  if (!selection.empty) tr.deleteSelection()
  const $at = tr.selection.$from
  const { parent } = $at
  // A block with nothing in it gives way to what is pasted there
  if (!opens && parent.isTextblock && !parent.content.size && $at.node(-1).childCount === 1 && parent.type.name !== "callout" && !inCell) {
    const from = $at.before(-1)
    tr.replaceWith(from, $at.after(-1), nodes)
    return tr.setSelection(Selection.near(tr.doc.resolve(from + group.content.size), -1))
  }
  // A paragraph at an end joins the text there, and any other block stands alone
  const doc = schema.topNodeType.create(null, group)
  const from = opens ? 3 : 1
  const to = doc.content.size - (isParagraph(list.at(-1)!) && (opens || list.length > 1) ? 3 : 1)
  return tr.replaceSelection(doc.slice(from, to))
}

/** Whether the document after `tr` is the one before with the blocks' text in place of the selection */
function holds(state: EditorState, tr: Transaction, blocks: Block[]) {
  const { from, to, ranges } = state.selection
  const after = letters(tr.doc)
  if (ranges.length > 1) return after.includes(textOf(blocks).replace(/\s/g, ""))
  return after === letters(state.doc, 0, from) + textOf(blocks).replace(/\s/g, "") + letters(state.doc, to)
}

/** The text of a part of a document without its spaces, with what the props of its blocks show */
function letters(doc: PMNode, from = 0, to = doc.content.size) {
  const shown = (node: PMNode) => (node.type.name === "hardBreak" ? "" : `${node.attrs.markdown ?? ""}${node.attrs.caption ?? ""}`)
  return doc.textBetween(from, to, "", shown).replace(/\s/g, "")
}

/** The blocks' text, a line for each block */
function textOf(blocks: Block[]): string {
  const inline = (content: Inline[]) => content.map((c) => (c.type === "link" ? c.content.map((r) => r.text).join("") : c.text)).join("")
  return blocks
    .flatMap((b) => {
      const { caption, markdown } = (b.props ?? {}) as Record<string, string>
      const text = Array.isArray(b.content) ? inline(b.content) : b.content?.rows.map((r) => r.cells.map(inline).join(" ")).join("\n")
      return [text, caption, markdown, textOf(b.children ?? [])].filter(Boolean)
    })
    .join("\n")
}
