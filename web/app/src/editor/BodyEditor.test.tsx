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

test("a read-only heading carries its anchor as its id, and a callout shows its kind", async () => {
  await renderWithRouter(
    <BodyView
      blocks={[
        { type: "heading", props: { level: 2, anchor: "sec-3" }, content: "Scope" },
        { type: "callout", props: { kind: "warning" }, content: "Careful" },
      ]}
    />,
  )
  expect(screen.getByRole("document", { name: "Body" })).toHaveAttribute("contenteditable", "false")
  expect(screen.getByRole("heading", { name: "Scope", level: 2 })).toHaveAttribute("id", "sec-3")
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

test.each([
  ["text", { "text/plain": "Use `a __init__ **b** _c_ ~~d~~ https://x.io/a` here" }],
  ["HTML", { "text/html": "<p>Use <code>a __init__ **b** _c_ ~~d~~ https://x.io/a</code> here</p>" }],
])("pasting code as %s keeps its characters and adds no style or link", async (_name, data: Record<string, string>) => {
  vi.stubGlobal("ClipboardEvent", class extends Event {})
  let editor: BodyEditorInstance | null = null
  await renderWithRouter(<BodyEditor blocks={paragraph("")} onChange={() => {}} onEditor={(e) => (editor ??= e)} />)
  const clipboardData = { types: Object.keys(data), getData: (type: string) => data[type] ?? "" }
  act(() => {
    fireEvent(editor!.prosemirrorView!.dom, Object.assign(new Event("paste", { bubbles: true, cancelable: true }), { clipboardData }))
  })
  expect(editor!.document[0].content).toEqual([run("Use "), run("a __init__ **b** _c_ ~~d~~ https://x.io/a", "code"), run(" here")])
  vi.unstubAllGlobals()
})

// Globbed, as in contract.test.ts
const [emptyLink] = Object.values(
  import.meta.glob<{ blocks: Blocks }>("../../../../internal/mdblocks/testdata/golden/empty-link.blocks.json", { eager: true, import: "default" }),
)

test("a body with links with no text or only a break renders, and an edit beside them keeps the links (WL-REQ-1867)", async () => {
  const onChange = vi.fn()
  let editor: BodyEditorInstance | null = null
  const blocks = [...emptyLink.blocks, ...paragraph("end")] as Blocks
  await renderWithRouter(<BodyEditor blocks={blocks} onChange={onChange} onEditor={(e) => (editor ??= e)} />)
  act(() => {
    editor!.updateBlock(editor!.document.at(-1)!, { content: "edited" })
  })
  const saved = JSON.stringify(onChange.mock.lastCall![0])
  expect(saved.match(/\[\]\(http:\/\/x\)/g)).toHaveLength(2)
  expect(saved.match(/\]\(http:\/\/y\)/g)).toHaveLength(2)
})

const run = (text: string, ...styles: string[]) => ({ type: "text", text, styles: Object.fromEntries(styles.map((s) => [s, true])) })
const link = (...content: ReturnType<typeof run>[]) => ({ type: "link", href: "http://x", content })

// Each selector is the code as the page shows it
test.each([
  ["a link", [link(run("x", "code"))], "code a"],
  ["bold", [run("x", "bold", "code")], "strong code"],
  ["italic", [run("x", "italic", "code")], "em code"],
  ["strikethrough", [run("x", "strike", "code")], "s code"],
  ["part of a bold text", [run("a ", "bold"), run("x", "bold", "code"), run(" b", "bold")], "strong code"],
  ["a link in every style", [link(run("a "), run("x", "bold", "italic", "strike", "code"))], "strong em s code a"],
])("code in %s loads, and an edit beside it keeps both (WL-REQ-1867)", async (_name, content, selector) => {
  const cell = { type: "tableContent", rows: [{ cells: [content] }] }
  const blocks = [{ type: "paragraph", content }, { type: "table", content: cell }, ...paragraph("end")] as Blocks
  const view = await renderWithRouter(<BodyView blocks={blocks} />)
  expect(document.querySelectorAll(selector)).toHaveLength(2)
  view.unmount()

  const onChange = vi.fn()
  let editor: BodyEditorInstance | null = null
  await renderWithRouter(<BodyEditor blocks={blocks} onChange={onChange} onEditor={(e) => (editor ??= e)} />)
  act(() => {
    editor!.updateBlock(editor!.document.at(-1)!, { content: "edited" })
  })
  const [paragraphBlock, tableBlock] = onChange.mock.lastCall![0]
  expect(paragraphBlock.content).toEqual(content)
  expect(tableBlock.content.rows[0].cells[0].content).toEqual(content)
})
