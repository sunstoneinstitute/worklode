import { type BlockNoteEditor, nodeToBlock } from "@blocknote/core"
import { type EditorState, Selection, TextSelection, type Transaction } from "prosemirror-state"

// A selection of text from one table cell to another, or from a cell to a
// block outside the table. ProseMirror deletes such a selection with the cell
// edges in it, which moves the text of other cells to other columns, and
// BlockNote copies nothing from it. Here only the selected text goes, and the
// cells stay.

type AnyEditor = BlockNoteEditor<any, any, any>

const inCell = ({ parent }: Selection["$from"]) => parent.type.name === "tableParagraph"

/** Whether text is selected across the edge of a table cell */
export function crossesCells({ selection }: EditorState) {
  const { $from, $to } = selection
  return selection instanceof TextSelection && !$from.sameParent($to) && (inCell($from) || inCell($to))
}

/** Deletes what is selected across cells, and leaves the cells */
export function clearSelected(state: EditorState): Transaction {
  const { from, to } = state.selection
  const parts: [number, number][] = []
  state.doc.nodesBetween(from, to, (node, pos) => {
    const end = pos + node.nodeSize
    const whole = pos >= from && end <= to
    if (whole && ["blockContainer", "blockGroup"].includes(node.type.name)) parts.push([pos, end])
    else if (node.isTextblock) parts.push([Math.max(from, pos + 1), Math.min(to, end - 1)])
    else return true
    return false
  })
  const { tr } = state
  for (const [start, end] of parts.reverse()) tr.delete(start, end)
  return tr.setSelection(TextSelection.create(tr.doc, from))
}

/** Copies or cuts a selection across cells. False when there is none. */
export function copyAcrossCells(editor: AnyEditor, event: ClipboardEvent): boolean {
  const view = editor.prosemirrorView!
  const { state } = view
  if (!crossesCells(state) || !event.clipboardData) return false
  const { $from, $to } = state.selection
  if (inCell($from) && inCell($to) && $from.start(-3) === $to.start(-3)) {
    event.preventDefault()
    const rows = selectedCells(state)
    event.clipboardData.setData("text/html", editor.blocksToHTMLLossy([{ type: "table", content: { type: "tableContent", headerRows: 1, rows: rows.blocks } }]))
    event.clipboardData.setData("text/plain", rows.text)
  } else {
    // BlockNote's own copy, which reads the selection
    view.someProp("handleDOMEvents", (handlers) => handlers.copy?.call(null as never, view, event))
  }
  if (event.type === "cut" && view.editable) view.dispatch(clearSelected(state).scrollIntoView())
  return true
}

/** The rows of a table that the selection touches, with only the selected text in them */
function selectedCells(state: EditorState) {
  const { $from, $to, from, to } = state.selection
  const at = $from.before(-3)
  const [top, bottom] = [$from.index(-3), $to.index(-3)]
  const { tr } = state
  const drop: [number, number][] = []
  $from.node(-3).descendants((node, offset) => {
    if (!node.isTextblock) return true
    const start = at + 1 + offset + 1
    const end = start + node.content.size
    if (end < from || start > to) drop.push([start, end])
    else drop.push([Math.max(start, to), end], [start, Math.min(end, from)])
    return false
  })
  for (const [start, end] of drop.sort((a, b) => b[0] - a[0])) if (end > start) tr.delete(start, end)
  const container = tr.doc.resolve(at).parent
  const { content } = nodeToBlock(container, tr.doc) as unknown as { content: { rows: { cells: unknown[] }[] } }
  const [left, right] = top === bottom ? [$from.index(-2), $to.index(-2) + 1] : [0, undefined]
  const lines: string[] = []
  tr.doc.nodeAt(at)!.forEach((row, _offset, r) => {
    if (r >= top && r <= bottom) lines.push(row.children.slice(left, right).map((cell) => cell.textBetween(0, cell.content.size, " ", " ")).join("\t"))
  })
  return { blocks: content.rows.slice(top, bottom + 1).map(({ cells }) => ({ cells: cells.slice(left, right) })) as never, text: lines.join("\n") }
}
