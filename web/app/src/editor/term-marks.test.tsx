import { act, screen } from "@testing-library/react"
import { beforeAll, expect, test, vi } from "vitest"
import type { components } from "@/api/schema"
import { renderWithRouter } from "@/test/render"
import { BodyEditor, type BodyEditorInstance, type Blocks } from "./BodyEditor"
import { BodyView } from "./BodyView"
import { linkTerms, termSlug } from "./term-marks"

type Block = components["schemas"]["EditorBlock"]
type Run = components["schemas"]["InlineContent"]

// Globbed, as in contract.test.ts: the image's web stage type-checks this file
// without internal/mdblocks.
const [golden] = Object.values(
  import.meta.glob<{ blocks: Blocks }>("../../../../internal/mdblocks/testdata/golden/term-marks.blocks.json", { eager: true, import: "default" }),
)

beforeAll(() => {
  for (const proto of [Range.prototype, Text.prototype]) {
    Object.assign(proto, { getClientRects: () => [], getBoundingClientRect: () => new DOMRect() })
  }
  Object.assign(document, { elementFromPoint: () => null, elementsFromPoint: () => [] })
})

const paragraph = (...content: Run[]): Block => ({ type: "paragraph", content })
const run = (text: string, offset = 0, styles?: Run["styles"]): Run => ({ type: "text", text, offset, ...(styles ? { styles } : {}) })
const link = (slug: string, ...content: Run[]): Run => ({ type: "link", href: `/projects/p1/term/${slug}`, content, offset: content[0].offset })

test("a mark becomes its shown text, linked, with byte offsets kept", () => {
  expect(linkTerms([paragraph(run("é [[Task]] and [[Edge Agent|agents]]."))], "p1")).toEqual([
    paragraph(run("é "), link("task", run("Task", 5)), run(" and ", 11), link("edge-agent", run("agents", 29)), run(".", 37)),
  ])
})

test("a mark split by a table cell's escaped pipe still links", () => {
  const cells = [[run("[[Task", 2), run("|tasks]]", 9)]]
  const table = { type: "table", content: { type: "tableContent", rows: [{ cells }] } } as unknown as Block
  const [got] = linkTerms([table], "p1")
  expect(got.content).toMatchObject({ rows: [{ cells: [[link("task", run("tasks", 10))]] }] })
})

test("code, link text and children", () => {
  const code = paragraph(run("[[Task]]", 1, { code: true }))
  const fence: Block = { type: "codeBlock", content: [run("[[Task]]")] }
  const linked = paragraph({ type: "link", href: "/x", content: [run("[Task]", 1)], offset: 1 })
  expect(linkTerms([code, fence, linked], "p1")).toEqual([code, fence, linked])
  expect(linkTerms([{ ...paragraph(run("x")), children: [paragraph(run("[[Task]]"))] }], "p1")[0].children).toEqual([
    paragraph(link("task", run("Task", 2))),
  ])
})

test("a mark with styled shown text links it, styles kept", () => {
  const bold = { bold: true }
  expect(linkTerms([paragraph(run("a [[Task|open "), run("tasks", 16, bold), run(" x]] b", 23))], "p1")).toEqual([
    paragraph(run("a "), link("task", run("open ", 9), run("tasks", 16, bold), run(" x", 23)), run(" b", 27)),
  ])
  // The style starts or ends beside the mark, or inside it
  expect(linkTerms([paragraph(run("[[Task]]"), run("(b)", 10, bold))], "p1")).toEqual([paragraph(link("task", run("Task", 2)), run("(b)", 10, bold))])
  expect(linkTerms([paragraph(run("[[Task|x ", 2, bold), run("tasks]]", 13))], "p1")).toEqual([
    paragraph(link("task", run("x ", 9, bold), run("tasks", 13))),
  ])
})

// Reading the whole line for each mark takes far longer than the limit
test("a long line of marks links in proportion to its length", { timeout: 5000 }, () => {
  const mark = [run("[[a|"), run("b", 0, { bold: true }), run("]] ")]
  const [got] = linkTerms([paragraph(...Array.from({ length: 20000 }, () => mark).flat())], "p1")
  expect((got.content as Run[]).filter((r) => r.type === "link")).toHaveLength(20000)
})

test("styles in the term or between the brackets make no link", () => {
  const bold = { bold: true }
  for (const block of [
    paragraph(run("[["), run("Task", 4, bold), run("]]", 10)),
    paragraph(run("[[Ta"), run("sk|tasks]]", 6, bold)),
    paragraph(run("[[Task]"), run("]", 9, bold)),
    paragraph(run("[[Task|"), run("tasks", 8, { code: true }), run("]]", 14)),
    paragraph(run("[[Task|"), run("]]", 9, bold)),
  ])
    expect(linkTerms([block], "p1")).toEqual([block])
})

// The blocks of `[[Task]]\\(x) b` and of "\\`[[a\\`b\\`c]]\\`"
test("a mark beside an escaped parenthesis or backtick links", () => {
  expect(linkTerms([paragraph(run("[[Task]]"), run("(x) b", 9))], "p1")).toEqual([paragraph(link("task", run("Task", 2)), run("(x) b", 9))])
  expect(linkTerms([paragraph(run("`[[a", 1), run("`b", 6), run("`c]]", 9), run("`", 14))], "p1")).toEqual([
    paragraph(run("`", 1), link("a-b-c", run("a", 4), run("`b", 6), run("`c", 9)), run("`", 14)),
  ])
})

test("a backslash before a mark keeps it literal", () => {
  const literal = paragraph(run("\\[[Task]] and \\[\\[Task|tasks]] and [[Task|tasks\\]]"))
  expect(linkTerms([literal], "p1")).toEqual([literal])
})

test("an edit in BodyEditor reports the marks and literal brackets beside it as they were", async () => {
  const onChange = vi.fn()
  let editor: BodyEditorInstance | null = null
  const blocks = [...golden.blocks, paragraph(run("end"))] as Blocks
  await renderWithRouter(<BodyEditor blocks={blocks} onChange={onChange} onEditor={(e) => (editor ??= e)} />)
  act(() => {
    editor!.updateBlock(editor!.document[2], { content: "edited" })
  })
  const [prose, table, edited] = onChange.mock.lastCall![0]
  const text = (runs: Run[]) => runs.map((r) => (r.styles?.bold ? `**${r.text}**` : r.styles?.italic ? `*${r.text}*` : r.styles?.code ? `\`${r.text}\`` : r.text)).join("")
  expect(text(prose.content)).toBe("A [[Task]] and [[Task|**tasks**]], then \\[\\[Task]] and `[[Task]]` beside *x*.")
  expect(table.content.rows[1].cells.map((c: { content: Run[] }) => text(c.content))).toEqual(["[[Task|*open* tasks]]", "\\[[Task|tasks]]"])
  expect(text(edited.content)).toBe("edited")
})

test("BodyView shows a table with an empty cell under a project's route", async () => {
  await renderWithRouter(<BodyView blocks={golden.blocks} />, { path: "/projects/p1/rule/3/edit" })
  expect(screen.getByRole("cell", { name: "x" })).toBeInTheDocument()
})

test("termSlug matches the server's", () => {
  expect(["Edge Agent", " done_state ", "C++ / Go", "Ångström 2"].map(termSlug)).toEqual(["edge-agent", "done-state", "c-go", "ångström-2"])
})

test("BodyView shows [[Task|tasks]] as a link reading tasks", async () => {
  await renderWithRouter(<BodyView blocks={[paragraph(run("Many [[Task|tasks]] run"))] as Blocks} />, { path: "/projects/p1/rule/3/edit" })
  expect(screen.getByRole("link", { name: "tasks" })).toHaveAttribute("href", "/projects/p1/term/task")
  expect(screen.getByRole("document", { name: "Body" })).toHaveTextContent("Many tasks run")
})
