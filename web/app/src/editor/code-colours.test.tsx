import { act, screen, waitFor } from "@testing-library/react"
import { beforeAll, expect, test, vi } from "vitest"
import { renderWithRouter } from "@/test/render"
import { BodyEditor, type BodyEditorInstance, type Blocks } from "./BodyEditor"
import { BodyView } from "./BodyView"
import { createChangesEditor } from "./body-diff"

// ProseMirror measures text, which jsdom does not lay out
beforeAll(() => {
  for (const proto of [Range.prototype, Text.prototype]) {
    Object.assign(proto, { getClientRects: () => [], getBoundingClientRect: () => new DOMRect() })
  }
  Object.assign(document, { elementFromPoint: () => null, elementsFromPoint: () => [] })
})

const code = (text: string, language: string, colours?: unknown[]) => ({ type: "codeBlock", props: { language }, content: [{ type: "text", text, styles: {} }], ...(colours ? { colours } : {}) })
// As the server sends them, a run for each line
const body = [
  { type: "bulletListItem", content: [{ type: "text", text: "One", styles: {} }], children: [{ ...code("", "go", [{ class: "k", start: 0, end: 6 }, { class: "mi", start: 7, end: 9 }]), content: [{ type: "text", text: "return 12\n", styles: {} }, { type: "text", text: "}\n", styles: {} }] }] },
  code("return 12", ""),
] as unknown as Blocks
const shown = (root: ParentNode = document) => [...root.querySelectorAll('[class^="hl-"]')].map((el) => `${el.className} ${el.textContent}`)

test("code shows the colours the server sent, and none where it sent none", async () => {
  await renderWithRouter(<BodyView blocks={body} />)
  expect(shown()).toEqual(["hl-k return", "hl-mi 12"])
})

test("code in the editor has them too, keeps them while it is typed in, and saves without them", async () => {
  const onChange = vi.fn()
  let editor: BodyEditorInstance | null = null
  await renderWithRouter(<BodyEditor blocks={body} onChange={onChange} onEditor={(made) => (editor = made ?? editor)} />)
  await screen.findByLabelText("Body")
  await waitFor(() => expect(shown()).toEqual(["hl-k return", "hl-mi 12"]))
  let at = 0
  editor!._tiptapEditor.state.doc.descendants((node, pos) => void (node.type.name === "codeBlock" && (at ||= pos + 1)))
  act(() => void editor!._tiptapEditor.commands.insertContentAt(at, "// "))
  await waitFor(() => expect(onChange).toHaveBeenCalled())
  expect(shown()).toEqual(["hl-k return", "hl-mi 12"])
  expect(JSON.stringify(onChange.mock.lastCall)).toContain("// return 12")
  expect(JSON.stringify(onChange.mock.lastCall)).not.toMatch(/colours|hl-/)
})

test("code that did not change keeps its colours in a comparison", () => {
  const { editor } = createChangesEditor(body, [{ type: "paragraph", content: "New" }, ...body] as Blocks)
  const host = document.body.appendChild(document.createElement("div"))
  editor.mount(host)
  expect(shown(host)).toEqual(["hl-k return", "hl-mi 12"])
  editor.unmount()
  host.remove()
})
