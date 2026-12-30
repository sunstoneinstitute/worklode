import { act, fireEvent } from "@testing-library/react"
import { TextSelection } from "prosemirror-state"
import { beforeAll, expect, test } from "vitest"
import { layoutShims, renderBody } from "@/test/editor"
import type { Blocks } from "./BodyEditor"

beforeAll(layoutShims)

const p = (content: string) => ({ type: "paragraph", content }) as Blocks[number]
const table = { type: "table", content: { type: "tableContent", headerRows: 1, rows: [{ cells: ["h1 h2", "k1 k2"] }, { cells: ["a1 a2", "b1 b2"] }] } } as Blocks[number]

/** An editor with the text from one word to the end of another selected */
async function selected(from: string, to: string) {
  const body = await renderBody([p("o1 o2"), table, p("p1 p2")])
  const at = (word: string) => {
    let pos = -1
    body.editor.prosemirrorState.doc.descendants((node, start) => {
      if (node.isText && node.text!.includes(word)) pos = start + node.text!.indexOf(word)
    })
    return pos
  }
  const selection = TextSelection.create(body.editor.prosemirrorState.doc, at(from), at(to) + 2)
  act(() => body.editor.prosemirrorView!.dispatch(body.editor.prosemirrorState.tr.setSelection(selection)))
  const data: Record<string, string> = {}
  return {
    ...body,
    data,
    clipboard(name: "copy" | "cut") {
      const clipboardData = { setData: (type: string, text: string) => (data[type] = text), clearData() {} }
      act(() => void fireEvent(body.editor.prosemirrorView!.dom, Object.assign(new Event(name, { bubbles: true, cancelable: true }), { clipboardData })))
    },
  }
}

const inTable = ["paragraph: o1 o2", "table: h1 h2 | k1 k2 / a1  |  b2", "paragraph: p1 p2"]
const outOfTable = ["paragraph: o1 ", "table:  h2 | k1 k2 / a1 a2 | b1 b2", "paragraph: p1 p2"]

test.each([
  ["Backspace", "a2", "b1", inTable],
  ["Delete", "o2", "h1", outOfTable],
])("%s over a selection across cells takes only what is selected", async (key, from, to, want) => {
  const { press, outline, editor } = await selected(from, to)
  press(key)
  expect(outline()).toEqual(want)
  act(() => void editor.undo())
  expect(outline()[1]).toBe("table: h1 h2 | k1 k2 / a1 a2 | b1 b2")
})

test("typing and pasting over a selection across cells leave the cells", async () => {
  const typed = await selected("a2", "b1")
  typed.type("xy")
  expect(typed.outline()[1]).toBe("table: h1 h2 | k1 k2 / a1 xy |  b2")
  typed.unmount()
  const pasted = await selected("a2", "b1")
  pasted.paste({ "text/plain": "xy" })
  expect(pasted.outline()[1]).toBe("table: h1 h2 | k1 k2 / a1 xy |  b2")
})

test("a selection across cells is copied as cells with the selected text", async () => {
  const { clipboard, data, outline } = await selected("a2", "b1")
  clipboard("copy")
  expect(data["text/plain"]).toBe("a2\tb1")
  expect(data["text/html"]).toMatch(/a2.*b1/)
  expect(outline()[1]).toBe("table: h1 h2 | k1 k2 / a1 a2 | b1 b2")
  clipboard("cut")
  expect(outline()).toEqual(inTable)
})

test("text copied in a cell goes in at the cursor of another", async () => {
  const { clipboard, data, cursor, paste, outline } = await selected("a2", "a2")
  clipboard("copy")
  expect(data["blocknote/html"]).toBeTruthy()
  cursor(2)
  paste(data)
  expect(outline()[1]).toBe("table: h1 h2 | k1 k2a2 / a1 a2 | b1 b2")
})
