import { expect, test } from "vitest"
import { type EditorBlock, firstDifference } from "./compare"

const t = (text: string, ...styles: string[]) => ({ type: "text", text, styles: Object.fromEntries(styles.map((s) => [s, true])) })
const p = (...content: object[]) => ({ type: "paragraph", props: {}, content, children: [] }) as unknown as EditorBlock
const block = (type: string, props: object, content: object[] = [], children: EditorBlock[] = []) => ({ type, props, content, children }) as unknown as EditorBlock

const item = (text: string, start?: number) => block("numberedListItem", { start }, [t(text)])

test.each<[string, EditorBlock[], EditorBlock[]]>([
  ["numbers said twice", [item("a", 3), item("b")], [item("a", 3), item("b", 9)]],
  ["empty paragraphs", [p(), p(t("a")), p(t("  "))], [p(t("a"))]],
  ["spaces at the ends and beside a line break", [p(t(" a \n b\n"))], [p(t("a\nb"))]],
  ["a style on a space", [p(t("a ", "bold"), t("b"))], [p(t("a", "bold"), t(" b"))]],
  ["how the runs are cut", [p(t("ab", "bold"))], [p(t("a", "bold"), t("b", "bold"))]],
  ["code cut at a line break", [p(t("a\nb", "code"))], [p(t("a", "code"), t("\n"), t("b", "code"))]],
  ["an address that is a link to itself", [p(t("see https://x.io/a"))], [p(t("see "), { type: "link", href: "https://x.io/a", content: [t("https://x.io/a")] })]],
  ["a list item's own line as its first paragraph", [block("bulletListItem", {}, [], [p(t("a"))])], [block("bulletListItem", {}, [t("a")])]],
  ["props that are not stored", [block("heading", { level: 2, isToggleable: false }, [t("a")])], [block("heading", { level: 2, anchor: "" }, [t("a")])]],
  ["a source block and what its Markdown reads back as", [block("source", { markdown: "a\n\nb" }), p(t("c"))], [p(t("a")), p(t("b")), p(t("c"))]],
])("%s are the same", (_name, shown, stored) => {
  expect(firstDifference(shown, stored)).toBeNull()
})

test.each<[string, EditorBlock[], EditorBlock[], string]>([
  ["a lost character", [p(t("ab"))], [p(t("a"))], "paragraph"],
  ["an inner space", [p(t("a  b"))], [p(t("a b"))], "paragraph"],
  ["a space in code", [block("codeBlock", { language: "go" }, [t("a \n")])], [block("codeBlock", { language: "go" }, [t("a\n")])], "codeBlock"],
  ["a style", [p(t("a", "bold"))], [p(t("a"))], "paragraph"],
  ["an address", [p({ type: "link", href: "https://x.io/a", content: [t("a")] })], [p(t("a"))], "paragraph"],
  ["nesting", [block("bulletListItem", {}, [t("a")], [p(t("b"))])], [block("bulletListItem", {}, [t("a")]), p(t("b"))], "paragraph"],
  ["a heading's anchor", [block("heading", { level: 2, anchor: "a" }, [t("a")])], [block("heading", { level: 2, anchor: "" }, [t("a")])], "heading"],
  ["a callout's own line", [block("callout", { kind: "note" }, [], [p(t("a"))])], [block("callout", { kind: "note" }, [t("a")])], "callout"],
  ["the number an item shows", [item("a"), p(), item("b")], [item("a"), item("b")], "numberedListItem"],
  ["what follows a source block", [block("source", { markdown: "a" }), p(t("c"))], [p(t("a")), p(t("d"))], "source"],
  ["a block that is gone", [p(t("a")), block("quote", {}, [t("b")])], [p(t("a"))], "quote"],
  ["a cell", [block("table", {}) , p(t("a"))].map((b, i) => (i ? b : ({ ...b, content: { rows: [{ cells: [[t("x")]] }] } } as never))), [block("table", {}), p(t("a"))].map((b, i) => (i ? b : ({ ...b, content: { rows: [{ cells: [{ content: [t("y")] }] }] } } as never))), "table"],
])("%s is a difference", (_name, shown, stored, type) => {
  expect(firstDifference(shown, stored)?.type).toBe(type)
})
