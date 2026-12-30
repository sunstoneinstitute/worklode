import { act } from "@testing-library/react"
import { Plugin } from "prosemirror-state"
import { beforeAll, expect, test, vi } from "vitest"
import { layoutShims, renderBody } from "@/test/editor"
import type { Blocks } from "./BodyEditor"
import { finishText } from "./storable"

beforeAll(layoutShims)

const p = (content: string, ...children: Blocks): Blocks[number] => ({ type: "paragraph", content, children })
const li = (content: string, ...children: Blocks): Blocks[number] => ({ type: "bulletListItem", content, children })

test("Tab nests a block under a list item or callout and nothing else", async () => {
  const { press, cursor, outline, editor } = await renderBody([p("a"), p("b"), li("c"), li("d"), { type: "callout", content: "e" }, p("f")])
  for (let i = 0; i < 6; i++) {
    cursor(i)
    press("Tab")
  }
  expect(outline()).toEqual(["paragraph: a", "paragraph: b", "bulletListItem: c", "  bulletListItem: d", "  callout: e", "  paragraph: f"])
  cursor(1)
  press("Tab")
  act(() => editor.nestBlock())
  expect(outline().slice(0, 2)).toEqual(["paragraph: a", "paragraph: b"])
})

const tree = [li("a", p("b", li("c")), li("d")), p("e")]

test.each([
  ["the parent becomes a paragraph", (e: any) => e.updateBlock(e.document[0], { type: "paragraph" }), ["paragraph: a", "paragraph: b", "bulletListItem: c", "bulletListItem: d", "paragraph: e"]],
  ["the parent becomes a heading", (e: any) => e.updateBlock(e.document[0], { type: "heading" }), ["heading: a", "paragraph: b", "bulletListItem: c", "bulletListItem: d", "paragraph: e"]],
  ["a block with children is inserted", (e: any) => e.insertBlocks([p("x", p("y", p("z")))], e.document[1], "after"), ["bulletListItem: a", "  paragraph: b", "  bulletListItem: c", "  bulletListItem: d", "paragraph: e", "paragraph: x", "paragraph: y", "paragraph: z"]],
])("children move out in order when %s, and undo restores them", async (_name, change, want) => {
  const { editor, outline } = await renderBody([...tree] as Blocks)
  act(() => void change(editor))
  expect(outline()).toEqual(want)
  act(() => void editor.undo())
  expect(outline()).toEqual(["bulletListItem: a", "  paragraph: b", "  bulletListItem: c", "  bulletListItem: d", "paragraph: e"])
  act(() => void editor.redo())
  expect(outline()).toEqual(want)
})

test("a body nested too deep to read back is flattened at the last level", async () => {
  let deep = li("0")
  for (let i = 1; i < 40; i++) deep = li(`${i}`, deep)
  const { outline } = await renderBody([deep])
  const lines = outline()
  expect(lines).toHaveLength(40)
  expect(lines.map((l) => l.trim())).toEqual(Array.from({ length: 40 }, (_, i) => `bulletListItem: ${39 - i}`))
  expect(Math.max(...lines.map((l) => l.search(/\S/) / 2))).toBe(30)
})

test("a heading stays on one line", async () => {
  const { type, press, outline, editor } = await renderBody([{ type: "heading", content: "" }])
  type("a")
  press("Enter", { shiftKey: true })
  type("b")
  expect(outline()).toEqual(["heading: a", "paragraph: b"])
  act(() => void editor.updateBlock(editor.document[1], { type: "heading", content: "x\ny" }))
  expect(outline()).toEqual(["heading: a", "heading: x y"])
})

test("a table keeps a header row and plain cells, with the text of merged ones", async () => {
  const cell = (content: string, props = {}) => ({ type: "tableCell", content, props })
  const table = (rows: unknown[][], more = {}) => ({ type: "table", content: { type: "tableContent", ...more, rows: rows.map((cells) => ({ cells })) } }) as unknown as Blocks[number]
  const { outline, editor } = await renderBody([
    table([["a", "b"], ["c", "d"]]),
    table([[cell("a", { colspan: 2 }), "b"], [cell("c", { rowspan: 2 }), "d", "e"], ["f", "g"]], { headerRows: 2, headerCols: 1 }),
  ])
  expect(outline()).toEqual(["table: a | b / c | d", "table: a |  | b / c | d | e /  | f | g"])
  for (const block of editor.document.slice(0, 2)) expect(block.content).toMatchObject({ headerRows: 1, headerCols: undefined })
  act(() => void editor.updateBlock(editor.document[0], table([["x", "y"], ["1", "2"], ["3", "4"]]) as never))
  expect(editor.document[0].content).toMatchObject({ headerRows: 1 })
})

test("colours, alignment, underline and toggles have no slot", async () => {
  const { editor, press, paste, cursor, onChange } = await renderBody([p("text")])
  act(() => editor._tiptapEditor.commands.selectAll())
  press("u", { ctrlKey: true })
  cursor(0)
  paste({ "text/html": '<p style="text-align:center;color:red;background-color:blue"><u>u</u> <span style="color:red">c</span></p>' })
  expect(onChange).toHaveBeenCalled()
  const json = JSON.stringify(editor.document)
  expect(json).toContain("u c")
  expect(json).not.toMatch(/olor|lign|underline|showPreview|previewWidth|isToggleable/)
})

test("a number of its own stays only on the item that starts a list", async () => {
  const n = (content: string, start: number) => ({ type: "numberedListItem", content, props: { start } }) as Blocks[number]
  const { editor } = await renderBody([n("a", 3), n("b", 7), p("x"), n("c", 1)])
  expect(editor.document.map((b) => (b.props as { start?: number }).start)).toEqual([3, undefined, undefined, undefined])
})

test.each([
  ["&copy; &#169; &#xA9; x", "© © © x"],
  ["AT&T; &nothing; &notit; &copy", "AT&T; &nothing; &notit; &copy"],
  ["\\&copy; \\\\&copy;", "\\&copy; \\\\©"],
  ["done :tada: :+1: ::tada: 10:30:15 :nope:", "done 🎉 👍 :🎉 10:30:15 :nope:"],
  ["https://x.io/:tada: `:tada:` x", "[https://x.io/:tada:](https://x.io/:tada:) <c>:tada:</c> x"],
])("typing %s shows what Markdown reads", async (typed, want) => {
  const { type, outline } = await renderBody([])
  type(typed)
  expect(outline()).toEqual([`paragraph: ${want}`])
})

test("entities and shortcodes stay as they are in loaded text, code blocks and after undo", async () => {
  const { type, cursor, outline, editor } = await renderBody([p("&copy; :tada: "), { type: "codeBlock", content: "" }, p("")])
  cursor(0)
  type("x&reg;")
  cursor(1)
  type("&copy; :tada:")
  expect(outline()).toEqual(["paragraph: &copy; :tada: x®", "codeBlock: &copy; :tada:"])
  cursor(2)
  type("&copy;")
  act(() => void editor.undo())
  expect(outline()).toHaveLength(2)
})

test("a shortcode after an open backtick waits for the code span to close or the cursor to leave", async () => {
  const { type, press, outline } = await renderBody([])
  type("`:tada:` and `&copy;")
  expect(outline()).toEqual(["paragraph: <c>:tada:</c> and `&copy;"])
  press("Enter")
  expect(outline()).toEqual(["paragraph: <c>:tada:</c> and `©"])
})

test.each([
  ["https://x.io/a_b:tada:?c=&copy; d", "[https://x.io/a_b:tada:?c=&copy;](https://x.io/a_b:tada:?c=&copy;) d"],
  ["(www.x.io/:100:), e", "([www.x.io/:100:](http://www.x.io/:100:)), e"],
  ["https://x.io:tada: xhttps://x.io/:tada:", "https://x.io🎉 xhttps://x.io/🎉"],
])("a pasted address that holds a shortcode or entity becomes a link: %s", async (pasted, want) => {
  const { editor, outline } = await renderBody([])
  act(() => editor._tiptapEditor.view.dispatch(editor.prosemirrorState.tr.insertText(pasted)))
  act(() => editor._tiptapEditor.view.dispatch(finishText(editor.prosemirrorState)))
  expect(outline()).toEqual([`paragraph: ${want}`])
})

test("{#id} at the end of a heading becomes its anchor in a document, and stays text in a task", async () => {
  const typed = "Scope {#sec-1}"
  const doc = await renderBody([{ type: "heading", content: "" }], { anchors: true })
  doc.type(typed)
  expect(doc.outline()).toEqual(["heading: Scope"])
  expect(doc.editor.document[0].props).toMatchObject({ anchor: "sec-1" })
  doc.unmount()
  const task = await renderBody([{ type: "heading", content: "" }])
  task.type(typed)
  expect(task.outline()).toEqual([`heading: ${typed}`])
  expect(task.editor.document[0].props).toMatchObject({ anchor: "" })
})

test("Tab, Shift+Tab and Enter move between cells without selecting the text there", async () => {
  const { editor, press, type, cursor, outline } = await renderBody([
    { type: "table", content: { type: "tableContent", headerRows: 1, rows: [{ cells: ["a", "b"] }, { cells: ["c", "d"] }] } },
  ])
  cursor(0)
  press("Tab")
  expect(editor.prosemirrorState.selection.empty).toBe(true)
  type("1")
  press("Enter")
  type("2")
  press("Tab", { shiftKey: true })
  type("3")
  expect(outline()).toEqual(["table: a | b1 / c3 | d2"])
})

test("Tab and Shift+Tab that change nothing keep the cursor in the editor", async () => {
  const { editor, press, type, cursor, outline } = await renderBody([p("a"), { type: "codeBlock", content: "x" }])
  for (const [at, shiftKey] of [[1, true], [0, false], [0, true]] as const) {
    cursor(at)
    const event = new KeyboardEvent("keydown", { key: "Tab", keyCode: 9, shiftKey, bubbles: true, cancelable: true })
    editor.prosemirrorView!.dom.dispatchEvent(event)
    expect(event.defaultPrevented).toBe(true)
  }
  press("Tab")
  type("b")
  expect(outline()).toEqual(["paragraph: ab", "codeBlock: x"])
})

const table = { type: "table", content: { type: "tableContent", headerRows: 1, rows: [{ cells: ["a", "b"] }] } } as Blocks[number]
const code: Blocks[number] = { type: "codeBlock", content: "x" }
const source: Blocks[number] = { type: "source", props: { markdown: "s" } }

test.each<[string, Blocks[number], string]>([
  ["a table", table, "table: ca | b"],
  ["code", code, "codeBlock: cx"],
])("Delete before %s moves into it", async (_name, block, want) => {
  const { press, type, cursor, outline } = await renderBody([p("p"), block, p("q")])
  cursor(0)
  press("Delete")
  type("c")
  expect(outline()).toEqual(["paragraph: p", want, "paragraph: q"])
})

test.each<[string, Blocks[number], string]>([
  ["a table", table, "table: a | b"],
  ["code", code, "codeBlock: x"],
])("Delete on an empty line before %s takes only the line away", async (_name, block, want) => {
  const { press, cursor, outline } = await renderBody([p("p"), p(""), block])
  cursor(1)
  press("Delete")
  expect(outline()).toEqual(["paragraph: p", want])
})

test.each([
  ["Backspace", 1],
  ["Delete", 0],
])("%s beside a source block selects it, and deletes it only when pressed again", async (key, at) => {
  const { press, editor, outline } = await renderBody([p("p"), source, p("q")])
  act(() => editor.setTextCursorPosition(editor.document[at * 2], at ? "start" : "end"))
  press(key)
  expect(outline()).toHaveLength(3)
  press(key)
  expect(outline()).toEqual(["paragraph: p", "paragraph: q"])
})

test.each(["bulletListItem", "numberedListItem"])("an empty %s takes the paragraph under it once the cursor is elsewhere", async (name) => {
  const block = { type: name, content: "", children: [p("a"), li("b")] } as Blocks[number]
  const { editor, type, cursor, outline } = await renderBody([p("x"), block])
  expect(outline()).toEqual(["paragraph: x", `${name}: a`, "  bulletListItem: b"])
  act(() => void editor.updateBlock(editor.document[1], { content: [] }))
  cursor(1)
  act(() => void editor.insertBlocks([p("c")], editor.document[1].children[0], "before"))
  type("d")
  expect(outline()).toEqual(["paragraph: x", `${name}: d`, "  paragraph: c", "  bulletListItem: b"])
  act(() => void editor.updateBlock(editor.document[1], { content: [] }))
  expect(outline()).toContain("  paragraph: c")
  cursor(2)
  type("e")
  expect(outline()).toEqual(["paragraph: x", `${name}: ce`, "  bulletListItem: b"])
})

test("an empty list item takes the first paragraph under it that has text", async () => {
  const { outline } = await renderBody([p("x"), { type: "bulletListItem", content: "", children: [p(""), p("\u00a0"), p("a")] } as Blocks[number]])
  expect(outline()).toEqual(["paragraph: x", "bulletListItem: \u00a0", "  paragraph: ", "  paragraph: a"])
})

const compose = (dom: HTMLElement, ...events: string[]) => events.forEach((name) => dom.dispatchEvent(new CompositionEvent(name, { bubbles: true })))

test("the document is kept storable after an input method, though the editor's plugins change as it ends", async () => {
  const { editor, type, outline } = await renderBody([])
  const { dom } = editor.prosemirrorView!
  act(() => compose(dom, "compositionstart"))
  type("&copy;")
  expect(outline()).toEqual(["paragraph: &copy;"])
  act(() => {
    compose(dom, "compositionend")
    editor._tiptapEditor.registerPlugin(new Plugin({}))
  })
  await vi.waitFor(() => expect(outline()).toEqual(["paragraph: ©"]))
  type("&reg;")
  expect(outline()).toEqual(["paragraph: ©®"])
})

test("a save right after an input method has the finished text", async () => {
  const { editor, type, outline } = await renderBody([])
  act(() => compose(editor.prosemirrorView!.dom, "compositionstart"))
  type("`:tada:")
  act(() => compose(editor.prosemirrorView!.dom, "compositionend"))
  act(() => editor.prosemirrorView!.dispatch(finishText(editor.prosemirrorState)))
  expect(outline()).toEqual(["paragraph: `🎉"])
})

test("text that is code no more is read as text is", async () => {
  const { editor, outline } = await renderBody([{ type: "codeBlock", content: ":tada: &copy;" }])
  act(() => void editor.updateBlock(editor.document[0], { type: "paragraph" }))
  expect(outline()).toEqual(["paragraph: 🎉 ©"])
})
