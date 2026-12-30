import { Plugin, Selection, TextSelection } from "prosemirror-state"
import type { EditorView } from "prosemirror-view"
import { clearSelected, crossesCells } from "./cells"

// Where typed text goes when there is more than a cursor. A block selected as
// a whole, as one is after it was dragged, is not text that a key replaces:
// the text goes on a new line below it. An input method gets a cursor to write
// at, because a browser that replaces a selection for it changes the page in
// ways ProseMirror misreads, with a letter left behind or a table emptied.

const isBlock = ({ selection }: EditorView["state"]) => ["node", "multiple-node"].includes(selection.toJSON().type)

/** Puts the cursor on a new line below a block that is selected as a whole. False when none is. */
export function lineBelowBlock(view: EditorView): boolean {
  const { state } = view
  if (!isBlock(state) || !view.editable) return false
  const { $to } = state.selection
  const at = $to.parent.type.name === "blockContainer" ? $to.after() : $to.pos
  const { blockContainer, paragraph } = state.schema.nodes
  const tr = state.tr.insert(at, blockContainer.create(null, paragraph.create()))
  view.dispatch(tr.setSelection(TextSelection.create(tr.doc, at + 2)).scrollIntoView())
  return true
}

/** Leaves a cursor where the selection was, with the style its text had */
function cursorOnly(view: EditorView) {
  const { state } = view
  const { selection } = state
  if (selection.empty) return
  if (isBlock(state)) {
    // No key press came first to make a line. The browser has counted the
    // letters before the text to come, so the cursor can go no further than here.
    const start = Selection.near(state.doc.resolve(selection.from), 1)
    if (start instanceof TextSelection) view.dispatch(state.tr.setSelection(start))
    else lineBelowBlock(view)
    return
  }
  if (crossesCells(state)) return view.dispatch(clearSelected(state))
  if ("$headCell" in selection) {
    // Of whole cells the browser selects the last one. Only that one makes room.
    const cell = (selection.$headCell as Selection["$from"]).pos
    const { tr } = state
    tr.delete(cell + 2, cell + state.doc.nodeAt(cell)!.nodeSize - 2)
    return view.dispatch(tr.setSelection(TextSelection.create(tr.doc, cell + 2)))
  }
  const tr = state.tr.deleteSelection()
  if (!(selection instanceof TextSelection)) return view.dispatch(tr.setSelection(Selection.near(tr.doc.resolve(tr.selection.from), 1)))
  // Deleting it keeps the style for the text to come. Before what is left of
  // a styled text or a link, the text has the style of what is before it.
  const marks = tr.storedMarks
  const rest = tr.selection.$from.nodeAfter
  const isRest = marks && rest && rest.marks.length === marks.length && marks.every((m) => m.isInSet(rest.marks))
  view.dispatch(isRest ? tr.setStoredMarks(null) : tr)
}

/** Whether a key press writes a character or starts an input method, and is no shortcut */
const writes = ({ key, ctrlKey, metaKey, altKey, isComposing }: KeyboardEvent) =>
  (key.length === 1 || key === "Dead" || key === "Process") && !ctrlKey && !metaKey && !isComposing && !(altKey && /[a-z0-9 ]/i.test(key))

export function watchTyping(view: EditorView, signal: AbortSignal) {
  const on = <K extends keyof HTMLElementEventMap>(name: K, run: (event: HTMLElementEventMap[K]) => void) =>
    view.dom.addEventListener(name, (event) => view.editable && !isField(event.target) && run(event), { capture: true, signal })
  on("keydown", (event) => void (writes(event) && lineBelowBlock(view)))
  on("keypress", () => void lineBelowBlock(view))
  on("compositionstart", () => cursorOnly(view))
  // Text that comes without a key: dictation, an emoji picker
  on("beforeinput", (event) => {
    if (!event.inputType.startsWith("insert") || event.isComposing || lineBelowBlock(view)) return
    if (crossesCells(view.state)) view.dispatch(clearSelected(view.state))
  })
  view.dom.addEventListener("click", (event) => {
    const box = event.target as HTMLInputElement
    // A press of the space bar is a click too, with no detail
    if (box.type !== "checkbox" || !event.detail || !view.editable) return
    const at = view.posAtDOM(box, 0)
    // The box is drawn anew, and takes the focus with it
    setTimeout(() => {
      if (signal.aborted) return
      cursorInBlock(view, at)
      view.focus()
    })
  }, { signal })
}

const isField = (target: EventTarget | null) => target instanceof Element && !!target.closest("textarea, input, select, button")

/** Puts the cursor at the end of the text of the block at `pos`. False when it has none. */
function cursorInBlock(view: EditorView, pos: number): boolean {
  const $at = view.state.doc.resolve(pos)
  const block = $at.parent.isTextblock ? $at.parent : $at.nodeAfter
  if (!block?.isTextblock) return false
  const start = $at.parent.isTextblock ? $at.start() : pos + 1
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, start + block.content.size)))
  return true
}

/** A click on a part of a block that isn't text, a callout's label or a heading's anchor, puts the cursor in the block */
export const clicks = new Plugin({
  props: {
    handleClick(view, _pos, event) {
      const target = event.target as Element
      const part = target.closest("[contenteditable=false]")
      if (event.button || isField(target) || !part || !view.dom.contains(part)) return false
      return cursorInBlock(view, view.posAtDOM(part, 0))
    },
  },
})
