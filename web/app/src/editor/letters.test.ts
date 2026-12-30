import { act } from "@testing-library/react"
import { TextSelection } from "prosemirror-state"
import { beforeAll, expect, test } from "vitest"
import { layoutShims, renderBody } from "@/test/editor"
import { finishText } from "./storable"

beforeAll(layoutShims)

/** An editor with the cursor put `at` characters into its text, as a click may put it */
async function clicked(text: string, at: number, type = "paragraph") {
  const body = await renderBody([{ type: type as "paragraph", content: text }])
  const { editor } = body
  act(() => editor.prosemirrorView!.dispatch(editor.prosemirrorState.tr.setSelection(TextSelection.create(editor.prosemirrorState.doc, 3 + at))))
  return { ...body, at: () => editor.prosemirrorState.selection.from - 3 }
}

test.each([
  ["an emoji", "a😄b", 2, 3],
  ["a skin tone", "a 👍🏽b", 4, 6],
  ["a flag", "a🇸🇪b", 3, 5],
  ["a family", "a👨‍👩‍👧b", 4, 9],
  ["an accent", "ae\u0301b", 2, 3],
  ["nothing: between two emoji", "😄😄", 2, 2],
  ["nothing: between two letters", "ab", 1, 1],
])("a cursor inside %s goes to its end", async (_name, text, at, want) => {
  expect((await clicked(text, at)).at()).toBe(want)
})

test("Enter, Shift+Enter and typing where a click left the cursor in an emoji keep it whole", async () => {
  const enter = await clicked("ab 😄", 4)
  enter.press("Enter")
  enter.type("c")
  expect(enter.outline()).toEqual(["paragraph: ab 😄", "paragraph: c"])
  enter.unmount()
  const line = await clicked("ab 😄", 4)
  line.press("Enter", { shiftKey: true })
  line.type("c")
  expect(line.outline()).toEqual(["paragraph: ab 😄\nc"])
})

test("no change parts the halves of an emoji", async () => {
  const { editor, outline } = await clicked("a😄b", 0)
  const change = (run: (tr: typeof editor.prosemirrorState.tr) => typeof editor.prosemirrorState.tr) => act(() => editor.prosemirrorView!.dispatch(run(editor.prosemirrorState.tr)))
  change((tr) => tr.split(5, 2))
  change((tr) => tr.insertText("x", 5))
  change((tr) => tr.delete(5, 7))
  expect(outline()).toEqual(["paragraph: a😄b"])
  // Another emoji with the same first half
  change((tr) => tr.insertText("\ude42", 5, 6))
  expect(outline()).toEqual(["paragraph: a🙂b"])
})

test("halves that come one by one make an emoji, and one that stays alone is not saved as text", async () => {
  const { editor, outline } = await clicked("a", 1)
  const type = (text: string) => act(() => editor.prosemirrorView!.dispatch(editor.prosemirrorState.tr.insertText(text)))
  type("\ud83d")
  type("\ude04")
  expect(outline()).toEqual(["paragraph: a😄"])
  type("\ud83d")
  act(() => editor.prosemirrorView!.dispatch(finishText(editor.prosemirrorState)))
  expect(outline()).toEqual(["paragraph: a😄\ufffd"])
})
