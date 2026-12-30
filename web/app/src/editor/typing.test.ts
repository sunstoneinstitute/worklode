import { act, fireEvent } from "@testing-library/react"
import { NodeSelection, TextSelection } from "prosemirror-state"
import { beforeAll, expect, test, vi } from "vitest"
import { layoutShims, renderBody } from "@/test/editor"
import type { Blocks } from "./BodyEditor"

beforeAll(layoutShims)

const table = { type: "table", content: { type: "tableContent", headerRows: 1, rows: [{ cells: ["h", "i"] }] } }
const image = { type: "image", props: { url: "https://x.io/a.png", caption: "c" } }
const outlines: Record<string, string> = { paragraph: "paragraph: a", table: "table: h | i", image: "image: https://x.io/a.png c", callout: "callout: d" }

/** An editor with its first block selected as a whole, as it is after a drag */
async function selectedBlock(type: string) {
  const block = { paragraph: { type, content: "a" }, table, image, callout: { type, content: "d" } }[type]
  const body = await renderBody([block, { type: "paragraph", content: "z" }] as Blocks)
  const { prosemirrorView: view } = body.editor
  act(() => view!.dispatch(view!.state.tr.setSelection(NodeSelection.create(view!.state.doc, 1))))
  return { ...body, view: view! }
}

test.each(["paragraph", "table", "image", "callout"])("typing and pasting with a whole %s selected write below it", async (type) => {
  const typed = await selectedBlock(type)
  typed.press("x")
  typed.type("x")
  expect(typed.outline()).toEqual([outlines[type], "paragraph: x", "paragraph: z"])
  typed.unmount()
  const pasted = await selectedBlock(type)
  pasted.paste({ "text/plain": "x" })
  expect(pasted.outline()).toEqual([outlines[type], "paragraph: x", "paragraph: z"])
})

test.each(["paragraph", "table", "callout"])("an input method starts at a cursor in a %s selected as a whole", async (type) => {
  const { view, outline } = await selectedBlock(type)
  act(() => void view.dom.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })))
  expect(view.state.selection).toBeInstanceOf(TextSelection)
  expect(view.state.selection.empty).toBe(true)
  expect(outline()).toEqual([outlines[type], "paragraph: z"])
})

test("an input method replaces selected text, in its style", async () => {
  const { editor, type, outline } = await renderBody([{ type: "paragraph", content: [{ type: "text", text: "ab ", styles: {} }, { type: "text", text: "cd", styles: { bold: true } }] }])
  const view = editor.prosemirrorView!
  act(() => view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 6, 8))))
  act(() => void view.dom.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })))
  expect(outline()).toEqual(["paragraph: ab "])
  type("é")
  expect(outline()).toEqual(["paragraph: ab <b>é</b>"])
})

test("a click in a link opens it, and puts the cursor there", async () => {
  const open = vi.spyOn(window, "open").mockImplementation(() => {
    throw new Error("unreadable address")
  })
  const { editor } = await renderBody([{ type: "paragraph", content: [{ type: "link", href: "https://x.io/a", content: "ab" }] }])
  const view = editor.prosemirrorView!
  const event = Object.assign(new MouseEvent("click"), {})
  Object.defineProperty(event, "target", { value: view.dom.querySelector("a") })
  // False leaves the click to the browser, which moves the cursor
  expect(view.someProp("handleClick", (handle) => handle(view, 4, event)) ?? false).toBe(false)
  expect(open).toHaveBeenCalledWith("https://x.io/a", "_blank", "noopener,noreferrer")
})

test("a click on a callout's label or a checkbox puts the cursor in that block", async () => {
  const { editor, type, outline } = await renderBody([
    { type: "paragraph", content: "a" },
    { type: "callout", content: "b" },
    { type: "checkListItem", content: "c" },
  ])
  const view = editor.prosemirrorView!
  const click = new MouseEvent("click")
  Object.defineProperty(click, "target", { value: view.dom.querySelector(".bn-callout [contenteditable=false]") })
  act(() => void view.someProp("handleClick", (handle) => handle(view, 1, click)))
  type("x")
  fireEvent.click(view.dom.querySelector("input[type=checkbox]")!, { detail: 1 })
  await vi.waitFor(() => expect(view.state.selection.$from.parent.type.name).toBe("checkListItem"))
  type("y")
  expect(outline()).toEqual(["paragraph: a", "callout: bx", "checkListItem: cy"])
})
