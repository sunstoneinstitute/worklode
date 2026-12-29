import { screen } from "@testing-library/react"
import { beforeAll, expect, test } from "vitest"
import type { components } from "@/api/schema"
import { renderWithRouter } from "@/test/render"
import type { Blocks } from "./BodyEditor"
import { BodyView } from "./BodyView"
import { linkTerms, termSlug } from "./term-marks"

type Block = components["schemas"]["EditorBlock"]
type Run = components["schemas"]["InlineContent"]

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
  const linked = paragraph(run("[[Task]](/x)"))
  expect(linkTerms([code, fence, linked], "p1")).toEqual([code, fence, linked])
  expect(linkTerms([{ ...paragraph(run("x")), children: [paragraph(run("[[Task]]"))] }], "p1")[0].children).toEqual([
    paragraph(link("task", run("Task", 2))),
  ])
})

test("termSlug matches the server's", () => {
  expect(["Edge Agent", " done_state ", "C++ / Go", "Ångström 2"].map(termSlug)).toEqual(["edge-agent", "done-state", "c-go", "ångström-2"])
})

test("BodyView shows [[Task|tasks]] as a link reading tasks", async () => {
  await renderWithRouter(<BodyView blocks={[paragraph(run("Many [[Task|tasks]] run"))] as Blocks} />, { path: "/projects/p1/rule/3/edit" })
  expect(screen.getByRole("link", { name: "tasks" })).toHaveAttribute("href", "/projects/p1/term/task")
  expect(screen.getByRole("textbox", { name: "Body" })).toHaveTextContent("Many tasks run")
})
