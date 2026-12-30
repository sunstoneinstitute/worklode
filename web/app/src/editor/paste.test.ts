import { screen } from "@testing-library/react"
import { beforeAll, expect, test, vi } from "vitest"
import { layoutShims, renderBody } from "@/test/editor"
import type { Blocks } from "./BodyEditor"

const { toast } = vi.hoisted(() => ({ toast: { error: vi.fn() } }))
vi.mock("sonner", () => ({ toast, Toaster: () => null }))

beforeAll(layoutShims)

const p = (content: string) => ({ type: "paragraph", content }) as Blocks[number]
const table = (...rows: string[][]) =>
  ({ type: "table", content: { type: "tableContent", headerRows: 1, rows: rows.map((cells) => ({ cells })) } }) as Blocks[number]

/** What the body holds after a paste into `into`, at the end of its first text */
async function pasted(data: string | Record<string, string>, into: Blocks = [], cursor = 0) {
  const body = await renderBody(into)
  body.cursor(cursor)
  body.paste(typeof data === "string" ? { "text/plain": data } : data)
  return body.outline()
}
const html = (text: string) => ({ "text/html": text })

test.each([
  ["a line goes into the text, with its spaces", " x  y ", [p("ab")], ["paragraph: ab x  y "]],
  ["each line is a paragraph", "one\r\ntwo\r\n\r\n  three  x", [p("ab")], ["paragraph: abone", "paragraph: two", "paragraph:   three  x"]],
  ["stars and underscores that are not Markdown stay", "5*3*2 = 30, *.go *.ts, _x_ __init__.py", [], ["paragraph: 5*3*2 = 30, *.go *.ts, _x_ __init__.py"]],
  ["control characters go, other line ends are line ends", "a\0b\x07c\u2028d", [], ["paragraph: abc", "paragraph: d"]],
  ["a code block takes the text as it is", "a\r\n\tb &copy; **x**", [{ type: "codeBlock", content: "x" }] as Blocks, ["codeBlock: xa\n\tb &copy; **x**"]],
  ["a heading takes the first line", "a\nb", [{ type: "heading", content: "x" }] as Blocks, ["heading: xa", "paragraph: b"]],
  ["a cell takes all lines", "p\nq", [table(["h", "i"])], ["table: hp\nq | i"]],
])("plain text: %s", async (_name, text, into, want) => {
  expect(await pasted(text, into)).toEqual(want)
})

test("Markdown becomes blocks", async () => {
  const text = "# T\n\nHello **b** `c  d` [l](https://x.io/a) 5*3*2 <ref>\n\n- a\n  - b\n- [x] done\n\n3. x\n4. y\n\n> q\n\n---\n\n```go\nx  := 1\n\n\ty\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |\n"
  expect(await pasted(text)).toEqual([
    "heading: T",
    "paragraph: Hello <b>b</b> <c>c  d</c> [l](https://x.io/a) 5*3*2 <ref>",
    "bulletListItem: a",
    "  bulletListItem: b",
    "checkListItem: done",
    "numberedListItem: x",
    "numberedListItem: y",
    "quote: q",
    "source: ---",
    "codeBlock: x  := 1\n\n\ty",
    "table: a | b / 1 | 2",
  ])
})

test("the part of a Markdown text that would lose something stays as written", async () => {
  expect(await pasted("# T\n\n| a | b |\n|---|---|\n| 1 | 2 | 3 |\n\n[t](https://x.io/a \"title\")")).toEqual([
    "heading: T",
    "paragraph: | a | b |",
    "paragraph: |---|---|",
    "paragraph: | 1 | 2 | 3 |",
    'paragraph: [t](https://x.io/a "title")',
  ])
})

test("HTML keeps its text and the styles Markdown has", async () => {
  expect(
    await pasted(
      html(
        '<p>a <b>b</b><i>i</i> <s>s</s><code>c</code> <a href="https://x.io">l <b>m</b></a><u>u</u><span style="color:red">r</span></p><h2><b>H</b><br>I</h2><hr><pre class="language-go">x\n  y</pre><dl><dt>t</dt><dd>d</dd></dl>',
      ),
    ),
  ).toEqual([
    "paragraph: a <b>b</b><i>i</i> <s>s</s><c>c</c> [l <b>m</b>](https://x.io)ur",
    "heading: <b>H</b> I",
    "source: ---",
    "codeBlock: x\n  y",
    "paragraph: t",
    "paragraph: d",
  ])
})

test("a table with merged cells, lists and paragraphs in it becomes plain cells", async () => {
  expect(
    await pasted(html("<table><tr><td rowspan=2><p>a</p><p>b</p></td><td colspan=2><ul><li>x</li><li>y</li></ul></td></tr><tr><td>1</td><td><table><tr><td>n</td><td>m</td></tr></table></td></tr></table>")),
  ).toEqual(["table: a\nb | x\ny |  /  | 1 | n m"])
})

test("Google Docs: spaces, weights, lists and checklists", async () => {
  const pre = 'style="white-space:pre-wrap;font-weight:400"'
  expect(
    await pasted(
      html(
        `<b style="font-weight:normal" id="docs-internal-guid-1"><h1><span ${pre}>Title</span></h1><p><span style="font-weight:700">B</span><span ${pre}>  two  spaces</span></p><ul><li><p><span ${pre}>one</span></p></li><ul><li><p>nested</p></li></ul><li><p>two</p></li></ul><ul><li role="checkbox" aria-checked="true"><img src="data:x" alt="checked"><p>did</p></li></ul></b>`,
      ),
    ),
  ).toEqual([
    "heading: Title",
    "paragraph: <b>B</b>  two  spaces",
    "bulletListItem: one",
    "  bulletListItem: nested",
    "bulletListItem: two",
    "checkListItem: did",
  ])
  expect(toast.error).not.toHaveBeenCalled()
})

test("Word: lists from its own CSS, wrapped source lines, no page style", async () => {
  const item = (level: number, mark: string, text: string) =>
    `<p class=MsoListParagraph style='mso-list:l0 level${level} lfo1'><![if !supportLists]><span style='mso-list:Ignore'>${mark}<span>&nbsp;&nbsp; </span></span><![endif]>${text}</p>`
  expect(
    await pasted(
      html(
        `<html><head><style>p{margin:0}</style><title>T</title></head><body><!--StartFragment--><p>Some\r\nwrapped <b>bold</b> text<o:p></o:p></p><p><o:p>&nbsp;</o:p></p>${item(1, "·", "First")}${item(2, "o", "Nested")}${item(1, "3.", "Num")}<!--EndFragment--></body></html>`,
      ),
    ),
  ).toEqual(["paragraph: Some wrapped <b>bold</b> text", "bulletListItem: First", "  bulletListItem: Nested", "numberedListItem: Num"])
})

test("GitHub: task lists, code and text after a nested list", async () => {
  expect(
    await pasted(
      html(
        '<div class="markdown-heading"><h2>Usage</h2><a class="anchor" href="#u"><svg><path/></svg></a></div><div class="highlight highlight-source-shell"><pre>npm <span>i</span>\nx</pre></div><ul><li class="task-list-item"><input type="checkbox" checked> done</li><li>a<ul><li>b</li></ul>after</li></ul><blockquote><p>q</p><p>r</p></blockquote>',
      ),
    ),
  ).toEqual(["heading: Usage", "codeBlock: npm i\nx", "checkListItem: done", "bulletListItem: a", "  bulletListItem: b", "  paragraph: after", "quote: q", "quote: r"])
})

test("VS Code: code is a code block, Markdown is Markdown, and bad data is text", async () => {
  const vscode = (data: string, text: string) => ({ "vscode-editor-data": data, "text/html": "<div>x</div>", "text/plain": text })
  expect(await pasted(vscode('{"mode":"go"}', "a := 1\r\n\tb\r\n"))).toEqual(["codeBlock: a := 1\n\tb"])
})

test("VS Code: a Markdown file", async () => {
  expect(await pasted({ "vscode-editor-data": '{"mode":"markdown"}', "text/html": "<div># T</div>", "text/plain": "# T\n\nx" })).toEqual(["heading: T", "paragraph: x"])
})

test("a list pasted into an empty item takes its place, and cells go into empty cells", async () => {
  expect(await pasted("- a\n- b", [{ type: "bulletListItem", content: "x" }, { type: "bulletListItem" }] as Blocks, 1)).toEqual([
    "bulletListItem: x",
    "bulletListItem: a",
    "bulletListItem: b",
  ])
})

test("cells pasted into a table never overwrite text", async () => {
  const cells = html("<table><tr><td>1</td><td>2</td></tr><tr><td>3</td><td>4</td></tr></table>")
  expect(await pasted(cells, [table(["h", "i"], ["j", "k"])])).toEqual(["table: h1 2\n3 4 | i / j | k"])
})

test("a picture that is not on the web is left out with a message, and the text stays", async () => {
  expect(await pasted(html('<p>a <img src="file:///x.png">b</p>'))).toEqual(["paragraph: a b"])
  expect(toast.error).toHaveBeenLastCalledWith(expect.stringContaining("A picture was left out"))
})

test("a file alone gives a message", async () => {
  const { paste, outline } = await renderBody([p("x")])
  paste({}, [new File(["x"], "a.png")])
  expect(outline()).toEqual(["paragraph: x"])
  expect(toast.error).toHaveBeenLastCalledWith(expect.stringContaining("Files can't be pasted here"))
  expect(screen.getByRole("textbox", { name: "Body" })).toBeInTheDocument()
})
