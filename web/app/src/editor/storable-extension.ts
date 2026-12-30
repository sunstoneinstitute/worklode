import { type BlockNoteEditor, createExtension } from "@blocknote/core"
import { Selection, type Transaction } from "prosemirror-state"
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

// What the parser itself reads as a link: `README.md` and `node.js` are names
const LINKED = /^(?:https?|ftp):\/\/|^www\.|@/i

/** The body editor's own rules: storable.ts after every change, and keys and links that agree with it */
export const bodyRules = createExtension(({ editor, options }: { editor: AnyEditor; options: { anchors: boolean } }) => ({
  key: "bodyRules",
  prosemirrorPlugins: [storable(options)],
  keyboardShortcuts: {
    // Tab does nothing on a block that can't be nested, nor Shift+Tab on one
    // that isn't: neither may take the writer out of the editor in mid-text.
    // They indent code. Escape leaves the editor.
    Tab: () => toCell(editor, "next") || (!inCode(editor) && !canNest(editor)),
    "Shift-Tab": () => toCell(editor, "previous") || (!inCode(editor) && !editor.canUnnestBlock()),
    Enter: () => toCell(editor, "below"),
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
