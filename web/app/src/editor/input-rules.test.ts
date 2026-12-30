import { beforeAll, expect, test } from "vitest"
import { layoutShims, renderBody } from "@/test/editor"

beforeAll(layoutShims)

test.each([
  // WL-1827: the character before the code span
  ["a`x` b", "a<c>x</c> b"],
  ["(`x`)", "(<c>x</c>)"],
  ["é`x`", "é<c>x</c>"],
  ["`a``b`", "<c>ab</c>"],
  ["` `", "` `"],
  ["\\`x`", "\\`x`"],
  ["**b** and *i* and ~~s~~ end", "<b>b</b> and <i>i</i> and <s>s</s> end"],
  ["(**b**)", "(<b>b</b>)"],
  ["__b__ _i_, end", "<b>b</b> <i>i</i>, end"],
  // Not Markdown, or a name: the marks stay
  ["2 * 3 * 4", "2 * 3 * 4"],
  ["a * b* c", "a * b* c"],
  ["*.go,*.ts", "*.go,*.ts"],
  ["_private_name x", "_private_name x"],
  ["__init__.py x", "__init__.py x"],
  ["a_b_c a*b*c 1~~2~~3", "a_b_c a*b*c 1~~2~~3"],
  ["** b ** ~~ s ~~", "** b ** ~~ s ~~"],
  ['"quote" 5. - > x', '"quote" 5. - > x'],
  ["and/or /usr/bin", "and/or /usr/bin"],
  ["see README.md and node.js now", "see README.md and node.js now"],
  ["at https://x.io/a now", "at [https://x.io/a](https://x.io/a) now"],
])("typing %s", async (typed, want) => {
  const { type, outline } = await renderBody([])
  type(typed)
  expect(outline()).toEqual([`paragraph: ${want}`])
})

test.each([
  ["- a\nb\n\nc", ["bulletListItem: a", "bulletListItem: b", "paragraph: c"]],
  ["3. a\nb", ["numberedListItem: a", "numberedListItem: b"]],
  ["0. a", ["paragraph: 0. a"]],
  ["1234567890. a", ["paragraph: 1234567890. a"]],
  ["[ ] a\n[x] b", ["checkListItem: a", "checkListItem: b"]],
  ["> a", ["quote: a"]],
  ["```go\nx := `1`", ["codeBlock: x := `1`"]],
  ["```what is this\nx", ["codeBlock: is this\nx"]],
  ["-\nb", ["paragraph: -", "paragraph: b"]],
  ["5.\nb", ["paragraph: 5.", "paragraph: b"]],
  ["\" a", ['paragraph: " a']],
  ["“ a", ["paragraph: “ a"]],
])("typing %s at the start of a line", async (typed, want) => {
  const { type, outline } = await renderBody([])
  type(typed)
  expect(outline()).toEqual(want)
})

test.each(["heading", "quote", "callout"] as const)("a list mark at the start of a %s is text", async (block) => {
  const { type, outline } = await renderBody([{ type: block, children: [] }])
  type("- a")
  expect(outline()).toEqual([`${block}: - a`])
})

test("a fence typed before text keeps the text", async () => {
  const { type, cursor, outline } = await renderBody([{ type: "paragraph", content: "keep me" }])
  cursor(0, "start")
  type("```go ")
  expect(outline()).toEqual(["codeBlock: keep me"])
})

test("a style typed over text that has one keeps both", async () => {
  const { type, cursor, outline } = await renderBody([{ type: "paragraph", content: [{ type: "text", text: "*a", styles: {} }, { type: "text", text: "b", styles: { bold: true } }] }])
  cursor(0)
  type("*")
  expect(outline()).toEqual(["paragraph: <i>a</i><b><i>b</i></b>"])
})
