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

// What the parser itself reads as a link: `README.md` and `node.js` are names
const LINKED = /^(?:https?|ftp):\/\/|^www\.|@/i

/** The body editor's own rules: storable.ts after every change, and keys and links that agree with it */
export const bodyRules = createExtension(({ editor, options }: { editor: AnyEditor; options: { anchors: boolean } }) => ({
  key: "bodyRules",
  prosemirrorPlugins: [storable(options)],
  keyboardShortcuts: {
    // Tab does nothing on a block that can't be nested. It moves between
    // table cells and indents code, and Escape then Tab leaves the editor.
    Tab: () => {
      const { parent } = editor.prosemirrorState.selection.$from
      if (parent.type.spec.code || parent.type.isInGroup("tableContent")) return false
      return !canNest(editor)
    },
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
