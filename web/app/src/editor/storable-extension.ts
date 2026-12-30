import { type BlockNoteEditor, createExtension } from "@blocknote/core"
import { type EditorState, NodeSelection, Selection, type Transaction } from "prosemirror-state"
import { clearSelected, copyAcrossCells, crossesCells } from "./cells"
import { insert } from "./paste"
import { checkAll, holdsBlocks, storable } from "./storable"

type AnyEditor = BlockNoteEditor<any, any, any>

/** Whether nesting the selected blocks gives a body that Markdown can store: they go under the block before them */
export function canNest(editor: AnyEditor) {
  const [first] = editor.getSelection()?.blocks ?? [editor.getTextCursorPosition().block]
  const parent = editor.getPrevBlock(first)
  return !!parent && holdsBlocks(parent.type)
}

const inCode = (editor: AnyEditor) => !!editor.prosemirrorState.selection.$from.parent.type.spec.code

/**
 * Moves the cursor from a table cell to another, to the end of its text.
 * BlockNote selects that text, and the next key typed would replace it.
 * False outside a table.
 */
function toCell(editor: AnyEditor, where: "next" | "previous" | "below") {
  const { selection, tr } = editor.prosemirrorState
  const { $from } = selection
  if ($from.parent.type.name !== "tableParagraph") return false
  const depth = $from.depth - 3
  const table = $from.node(depth)
  const width = table.child(0).childCount
  const index = $from.index(depth) * width + $from.index(depth + 1) + { next: 1, previous: -1, below: width }[where]
  if (index < 0 || index >= table.childCount * width) return true
  let pos = $from.start(depth)
  const row = Math.floor(index / width)
  for (let i = 0; i < row; i++) pos += table.child(i).nodeSize
  for (let i = 0; i <= index % width; i++) pos += table.child(row).child(i).nodeSize
  // `pos` is after the cell's last token but for the row's own start
  editor.prosemirrorView?.dispatch(tr.setSelection(Selection.near(tr.doc.resolve(pos - 1), -1)).scrollIntoView())
  return true
}

/** Enter before a table or a callout that starts the body, where no text line is, makes one */
function lineAtGap(editor: AnyEditor) {
  if (editor.prosemirrorState.selection.toJSON().type !== "gapcursor") return false
  const [line] = editor.insertBlocks([{ type: "paragraph" }], editor.document[0], "before")
  editor.setTextCursorPosition(line, "start")
  return true
}

const AWAY = ["", "Mod-", "Alt-", "Shift-"]

/**
 * Backspace at the start of a block and Delete at the end of one, with or
 * without a key that deletes more. BlockNote joins the text of two blocks, but
 * where one can't take the other's (a table, code, an image, source) it
 * deletes the neighbour with all that is in it. Here an image or source is
 * selected first, and the cursor moves into a table or code.
 */
function deleteKeys(editor: AnyEditor, key: "Backspace" | "Delete") {
  const run = (more: boolean) => {
    const state = editor.prosemirrorState
    if (crossesCells(state)) {
      editor.prosemirrorView?.dispatch(clearSelected(state).scrollIntoView())
      return true
    }
    const { selection, doc, tr } = state
    const { $from, empty } = selection
    const block = $from.parent
    const back = key === "Backspace"
    if (!empty || !block.isTextblock || $from.node(-1).type.name !== "blockContainer") return false
    if ($from.parentOffset !== (back ? 0 : block.content.size)) return false
    // The browser's own word deletion would join the two blocks in the page
    const leave = () => more && editor._tiptapEditor.commands.keyboardShortcut(key)
    const at = nextContent(doc, back ? $from.before() : $from.after(), back)
    // Backspace first makes another block a paragraph
    if (at === null || (back && block.type.name !== "paragraph")) return leave()
    const next = doc.nodeAt(at)!
    const lone = !block.content.size && $from.node(-1).childCount === 1
    if (next.isAtom) {
      if (back && lone) return leave()
      editor.prosemirrorView?.dispatch(tr.setSelection(NodeSelection.create(doc, at)).scrollIntoView())
      return true
    }
    if (back || !(next.type.name === "table" || next.type.spec.code || block.type.spec.code)) return leave()
    if (lone) {
      const { block: here, nextBlock } = editor.getTextCursorPosition()
      if (nextBlock) {
        editor.transact(() => {
          editor.setTextCursorPosition(nextBlock, "start")
          editor.removeBlocks([here])
        })
        return true
      }
    }
    editor.prosemirrorView?.dispatch(tr.setSelection(Selection.near(doc.resolve(at + 1), 1)).scrollIntoView())
    return true
  }
  return Object.fromEntries(AWAY.map((keys) => [`${keys}${key}`, () => run(keys !== "")]))
}

/** Where the content of the block before or after `pos` starts, in reading order */
function nextContent(doc: EditorState["doc"], pos: number, back: boolean): number | null {
  for (let at = pos; at > 0 && at < doc.content.size; at += back ? -1 : 1) {
    const $at = doc.resolve(at)
    const node = back ? $at.nodeBefore : $at.nodeAfter
    if (node && $at.parent.type.name === "blockContainer" && node.type.name !== "blockGroup") return back ? at - node.nodeSize : at
  }
  return null
}

// What the parser itself reads as a link: `README.md` and `node.js` are names
const LINKED = /^(?:https?|ftp):\/\/|^www\.|@/i

/** The body editor's own rules: storable.ts after every change, and keys and links that agree with it */
export const bodyRules = createExtension(({ editor, options }: { editor: AnyEditor; options: { anchors: boolean } }) => ({
  key: "bodyRules",
  prosemirrorPlugins: [storable(options)],
  keyboardShortcuts: {
    // Tab does nothing on a block that can't be nested, nor Shift+Tab on one
    // that isn't: neither may take the writer out of the editor in mid-text.
    // Tab indents code. Escape leaves the editor.
    Tab: () => toCell(editor, "next") || (!inCode(editor) && !canNest(editor)),
    "Shift-Tab": () => toCell(editor, "previous") || inCode(editor) || !editor.canUnnestBlock(),
    Enter: () => toCell(editor, "below") || lineAtGap(editor),
    ...deleteKeys(editor, "Backspace"),
    ...deleteKeys(editor, "Delete"),
  },
  mount({ dom, signal }) {
    // What is dropped from outside goes the way of a paste
    const onDrop = (event: DragEvent) => {
      const view = editor.prosemirrorView
      if (!view?.editable || view.dragging || !event.dataTransfer) return
      event.preventDefault()
      event.stopPropagation()
      const at = view.posAtCoords({ left: event.clientX, top: event.clientY })
      if (at) view.dispatch(view.state.tr.setSelection(Selection.near(view.state.doc.resolve(at.pos))))
      insert(editor, event.dataTransfer)
      view.focus()
    }
    dom.addEventListener("drop", onDrop, { capture: true, signal })
    const onCopy = (event: ClipboardEvent) => {
      if (copyAcrossCells(editor, event)) event.stopImmediatePropagation()
    }
    dom.addEventListener("copy", onCopy, { capture: true, signal })
    dom.addEventListener("cut", onCopy, { capture: true, signal })
    dom.addEventListener("dragstart", (event) => crossesCells(editor.prosemirrorState) && event.preventDefault(), { capture: true, signal })
    dom.addEventListener(
      "compositionstart",
      () => {
        const state = editor.prosemirrorState
        if (crossesCells(state)) editor.prosemirrorView?.dispatch(clearSelected(state))
      },
      { capture: true, signal },
    )
    // A draft kept by an older version may hold what this one refuses
    editor.prosemirrorView?.dispatch(checkAll(editor.prosemirrorState))
    // BlockNote links any word with a known domain ending when a space follows
    const autolink = editor.prosemirrorState.plugins.find((p) => (p as unknown as { key: string }).key.startsWith("autolink$"))
    const append = autolink?.spec.appendTransaction
    if (!autolink || !append) return
    autolink.spec.appendTransaction = (trs, before, state) => {
      const linked: Transaction | null | undefined = append.call(autolink, trs, before, state)
      const keep = linked?.steps.filter((step) => {
        const { from, to } = step as unknown as { from: number; to: number }
        return LINKED.test(state.doc.textBetween(from, to))
      })
      if (!keep?.length) return
      const tr = state.tr
      for (const step of keep) tr.step(step)
      return tr
    }
  },
}))
