import { type EditorState, Plugin, TextSelection, type Transaction } from "prosemirror-state"

// One letter on the screen may be several characters: an emoji is two halves
// (a surrogate pair), a flag or a family is a row of emoji, "é" may be an "e"
// and an accent. A click just after an emoji can leave the browser's cursor
// between its halves, where Enter would cut it in two that no one can read.
// No cursor stays inside a letter, and no change parts two halves.

type Node = EditorState["doc"]

const segmenter = new Intl.Segmenter()
// More characters than a letter has, to find where it starts and ends
const NEAR = 64
const isHigh = (unit: number) => unit >= 0xd800 && unit < 0xdc00
const isLow = (unit: number) => unit >= 0xdc00 && unit < 0xe000

/** The text around a position in its block, with one character for anything else. The position is at `at` in it. */
function around(doc: Node, pos: number, size = NEAR) {
  const $pos = doc.resolve(pos)
  if (!$pos.parent.isTextblock) return null
  const at = Math.min(size, $pos.parentOffset)
  const end = Math.min($pos.parent.content.size, $pos.parentOffset + size)
  return { text: $pos.parent.textBetween($pos.parentOffset - at, end, undefined, "\n"), at }
}

/** Whether a position is between the halves of a character */
function isInPair(doc: Node, pos: number) {
  const near = around(doc, pos, 1)
  return !!near && near.at === 1 && isHigh(near.text.charCodeAt(0)) && isLow(near.text.charCodeAt(1))
}

/** The end of the letter that a position is inside of, or the position */
function letterEnd(doc: Node, pos: number) {
  const near = around(doc, pos)
  if (!near || !/[^\0-\u02ff]/.test(near.text)) return pos
  // The part starts at a space, so not inside a letter
  const from = Math.max(0, near.text.lastIndexOf(" ", near.at - 1))
  for (const { index, segment } of segmenter.segment(near.text.slice(from))) {
    const start = from + index
    if (start >= near.at) break
    if (start + segment.length > near.at) return pos + start + segment.length - near.at
  }
  return pos
}

/** Whether a change leaves one half of a character without the other */
function partsPair(tr: Transaction) {
  return tr.steps.some((step, i) => {
    const [before, after] = [tr.docs[i], tr.docs[i + 1] ?? tr.doc]
    let parts = false
    step.getMap().forEach((from, to, newFrom, newTo) => {
      parts ||= (isInPair(before, from) && !isInPair(after, newFrom)) || (isInPair(before, to) && !isInPair(after, newTo))
    })
    return parts
  })
}

/** Takes out the halves that stand alone in the text blocks between two positions */
export function dropHalves(tr: Transaction, from: number, to: number) {
  const found: number[] = []
  tr.doc.nodesBetween(from, Math.min(to, tr.doc.content.size), (node, pos) => {
    if (!node.isText) return true
    for (const { index } of node.text!.matchAll(/\p{Surrogate}/gu)) found.push(pos + index)
    return false
  })
  for (const pos of found.reverse()) tr.insertText("\uFFFD", pos, pos + 1)
}

export const wholeLetters = new Plugin({
  filterTransaction: (tr) => !tr.docChanged || !!tr.getMeta("history$") || !partsPair(tr),
  appendTransaction(trs, _before, state) {
    const { selection, doc } = state
    if (!(selection instanceof TextSelection) || !trs.some((tr) => tr.selectionSet || tr.docChanged)) return
    // While a flag is typed, the cursor is between its two characters
    const end = trs.some((tr) => tr.docChanged) ? (pos: number) => (isInPair(doc, pos) ? pos + 1 : pos) : (pos: number) => letterEnd(doc, pos)
    const { anchor, head } = selection
    const [a, h] = [end(anchor), end(head)]
    if (a !== anchor || h !== head) return state.tr.setSelection(TextSelection.create(doc, a, h))
  },
})
