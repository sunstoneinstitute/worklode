import { act, fireEvent, screen } from "@testing-library/react"
import { TableHandlesExtension } from "@blocknote/core/extensions"
import userEvent from "@testing-library/user-event"
import { beforeAll, expect, test, vi } from "vitest"
import { renderWithRouter } from "@/test/render"
import { BodyEditor, type BodyEditorInstance, type Blocks } from "./BodyEditor"
import { BodyView } from "./BodyView"

const paragraph = (text: string): Blocks => [{ type: "paragraph", content: text }]

// ProseMirror measures text and BlockNote's side menu hit-tests the pointer,
// neither of which jsdom lays out
beforeAll(() => {
  for (const proto of [Range.prototype, Text.prototype]) {
    Object.assign(proto, { getClientRects: () => [], getBoundingClientRect: () => new DOMRect() })
  }
  Object.assign(document, { elementFromPoint: () => null, elementsFromPoint: () => [] })
})

test("reports blocks on edit, not on mount", async () => {
  const onChange = vi.fn()
  await renderWithRouter(<BodyEditor blocks={paragraph("hi")} onChange={onChange} />)
  expect(onChange).not.toHaveBeenCalled()
  await userEvent.type(screen.getByRole("textbox", { name: "Body" }), " there")
  expect(onChange).toHaveBeenLastCalledWith(expect.arrayContaining([expect.objectContaining({ type: "paragraph" })]))
})

test("a source block shows its Markdown verbatim and reports edits as props.markdown", async () => {
  const onChange = vi.fn()
  const markdown = "<b>raw</b>\n{{< include x.qmd >}}"
  await renderWithRouter(<BodyEditor blocks={[{ type: "source", props: { markdown } }]} onChange={onChange} />)
  const textarea = screen.getByRole("textbox", { name: "Markdown source" })
  expect(textarea).toHaveValue(markdown)
  await userEvent.type(textarea, "!")
  expect(onChange).toHaveBeenLastCalledWith(
    expect.arrayContaining([expect.objectContaining({ type: "source", props: { markdown: `${markdown}!` } })]),
  )
})

test("a heading shows its anchor and a callout its kind, read-only", async () => {
  await renderWithRouter(
    <BodyView
      blocks={[
        { type: "heading", props: { level: 2, anchor: "sec-3" }, content: "Scope" },
        { type: "callout", props: { kind: "warning" }, content: "Careful" },
      ]}
    />,
  )
  expect(screen.getByRole("textbox", { name: "Body" })).toHaveAttribute("contenteditable", "false")
  expect(screen.getByText("#sec-3")).toBeInTheDocument()
  expect(screen.getByText("warning")).toBeInTheDocument()
})

// jsdom cannot open the handle's Base UI menu, so this calls what its "Add
// row below" item calls, on the row the hover picked
test("a table as the server sends it shows its handles on hover and grows a row (WL-REQ-1871)", async () => {
  const onChange = vi.fn()
  let editor: BodyEditorInstance | null = null
  // A table as GET ?as=blocks serves it: no `id` (internal/mdblocks golden profile.blocks.json)
  const table = {
    type: "table",
    content: {
      type: "tableContent",
      columnWidths: [null, null],
      headerRows: 1,
      rows: [
        { cells: [[{ type: "text", text: "Name", styles: {} }], [{ type: "text", text: "Value", styles: {} }]] },
        { cells: [[{ type: "text", text: "a", styles: {} }], [{ type: "text", text: "1", styles: {} }]] },
      ],
    },
  } as unknown as Blocks[number]
  await renderWithRouter(<BodyEditor blocks={[table]} onChange={onChange} onEditor={(e) => (editor ??= e)} />)
  fireEvent.mouseMove(document.querySelector(".bn-editor td")!)
  await vi.waitFor(() => expect(document.querySelectorAll(".bn-table-handle")).toHaveLength(2))
  const handles = editor!.getExtension(TableHandlesExtension)!
  act(() => handles.addRowOrColumn(handles.store.state!.rowIndex!, { orientation: "row", side: "below" }))
  const [grown] = onChange.mock.lastCall![0]
  expect(grown.content.rows).toHaveLength(3)
})

// `<title>` in particular: the HTML parser swallows everything after it
const tags = `every entry shows the item's "<ref> <state> <title>"`
test.each([
  ["plain text", { "text/plain": `${tags}\n\nAfter **b**` }, [tags, "After b"]],
  ["a code span and an autolink", { "text/plain": "`<title>` at <https://x.io/a> end" }, ["<title> at https://x.io/a end"]],
  ["VS Code", { "vscode-editor-data": '{"mode":"go"}', "text/plain": `${tags}\nAfter` }, [`${tags}\nAfter`]],
])("pasting %s keeps <tag> text and what follows it", async (_name, data: Record<string, string>, want) => {
  // jsdom has no ClipboardEvent, which ProseMirror constructs
  vi.stubGlobal("ClipboardEvent", class extends Event {})
  let editor: BodyEditorInstance | null = null
  await renderWithRouter(<BodyEditor blocks={paragraph("")} onChange={() => {}} onEditor={(e) => (editor ??= e)} />)
  const clipboardData = { types: Object.keys(data), getData: (type: string) => data[type] ?? "" }
  act(() => {
    fireEvent(editor!.prosemirrorView!.dom, Object.assign(new Event("paste", { bubbles: true, cancelable: true }), { clipboardData }))
  })
  const texts: string[] = []
  editor!.prosemirrorState.doc.descendants((node) => {
    if (node.isTextblock && node.textContent) texts.push(node.textContent)
  })
  expect(texts).toEqual(want)
  vi.unstubAllGlobals()
})

// Globbed, as in contract.test.ts
const [emptyLink] = Object.values(
  import.meta.glob<{ blocks: Blocks }>("../../../../internal/mdblocks/testdata/golden/empty-link.blocks.json", { eager: true, import: "default" }),
)

test("a body with a link with no text renders, and an edit beside it keeps the link (WL-REQ-1867)", async () => {
  const onChange = vi.fn()
  let editor: BodyEditorInstance | null = null
  const blocks = [...emptyLink.blocks, ...paragraph("end")] as Blocks
  await renderWithRouter(<BodyEditor blocks={blocks} onChange={onChange} onEditor={(e) => (editor ??= e)} />)
  act(() => {
    editor!.updateBlock(editor!.document.at(-1)!, { content: "edited" })
  })
  expect(JSON.stringify(onChange.mock.lastCall![0]).match(/\[\]\(http:\/\/x\)/g)).toHaveLength(2)
})
