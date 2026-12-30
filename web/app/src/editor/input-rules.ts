import type { Extension } from "@blocknote/core"
import type { EditorState } from "prosemirror-state"

// Markdown typed in the editor. A rule takes away the marks and nothing else:
// every other character typed stays. BlockNote's own rules do not keep to that
// (they eat the character before a code span, WL-1827, both stars of
// "2 * 3 *", a quotation mark that starts a line), so these replace them.

type BlockRule = NonNullable<Extension["inputRules"]>[number]
// Tiptap's InputRule. Tiptap reads its fields only, so a plain object will do.
interface InlineRule {
  find: RegExp
  undoable: boolean
  handler: (props: { state: EditorState; range: { from: number; to: number }; match: RegExpMatchArray }) => null | void
}
type Style = "bold" | "italic" | "strike" | "code"

// The marks stand at the edges of a word: "2 * 3 * 4" and "a_b_c" are text. An
// underscore also needs an end of the word after it, so that `_private_name`
// and `__init__.py` stay, and a star none of "*.go,*.ts".
const marks: Record<Style, { find: RegExp; mark: string }[]> = {
  bold: [
    { find: /(?<![\p{L}\p{N}\\*])\*\*(?![\s*])[^*]+(?<!\s)\*\*$/u, mark: "**" },
    { find: /(?<![\p{L}\p{N}\\_])__(?![\s_])[^_]+(?<!\s)__(\.?\s|[,;:!?)\]])$/u, mark: "__" },
  ],
  italic: [
    { find: /(?<![\p{L}\p{N}\\*])\*(?![\s*.,/])[^*]+(?<!\s)\*$/u, mark: "*" },
    { find: /(?<![\p{L}\p{N}\\_])_(?![\s_])[^_]+(?<!\s)_(\.?\s|[,;:!?)\]])$/u, mark: "_" },
  ],
  strike: [{ find: /(?<![\p{L}\p{N}\\~])~~(?![\s~])[^~]+(?<!\s)~~$/u, mark: "~~" }],
  code: [
    { find: /(?<![`\\])`[^`]*[^`\s][^`]*`$/u, mark: "`" },
    // The text typed between two backticks already there
    { find: /(?<![`\\])`[^`]*[^`\s][^`]*`(\s)$/u, mark: "`" },
  ],
}

/** The rules that turn `**bold**`, `*italic*`, `~~struck~~` and `` `code` `` into a style */
export function inlineInputRules(style: Style): InlineRule[] {
  return marks[style].map(({ find, mark }) => ({
    find,
    undoable: true,
    // `range` covers the whole match, with the character just typed
    handler({ state: { tr, schema }, range, match }) {
      const from = range.from
      const close = range.to - (match[1]?.length ?? 0) - mark.length
      const { code } = schema.marks
      const inCode = (at: number) => tr.doc.rangeHasMark(at, at + mark.length, code)
      if (inCode(from) || inCode(close)) return null
      tr.delete(close, close + mark.length).delete(from, from + mark.length)
      tr.addMark(from, close - mark.length, schema.marks[style].create())
      if (!match[1]) tr.removeStoredMark(schema.marks[style])
    },
  }))
}

const LISTS = ["bulletListItem", "numberedListItem", "checkListItem"]

// A rule at the start of a paragraph or list item. In a heading, a quote or a
// callout the characters stay: the block is not turned into another.
const rule = (find: RegExp, block: (match: RegExpMatchArray) => { type: string; props?: object }): BlockRule => ({
  find,
  replace({ match, editor }) {
    const { type } = editor.getTextCursorPosition().block
    return type === "paragraph" || LISTS.includes(type) ? (block(match) as ReturnType<BlockRule["replace"]>) : undefined
  },
})

/**
 * The rules that turn a paragraph into another block, by that block's type.
 * All but a code fence take a space, not Enter: BlockNote tries a rule on
 * Enter as if "\n" were typed.
 */
export const blockInputRules: Record<string, BlockRule[] | undefined> = {
  bulletListItem: [rule(/^[-+*] $/, () => ({ type: "bulletListItem" }))],
  numberedListItem: [
    // Markdown's list numbers have nine digits at most
    rule(/^([1-9]\d{0,8})\. $/, ([, n]) => ({ type: "numberedListItem", props: { start: n === "1" ? undefined : Number(n) } })),
  ],
  checkListItem: [
    rule(/^\[ ?\] $/, () => ({ type: "checkListItem", props: { checked: false } })),
    rule(/^\[[xX]\] $/, () => ({ type: "checkListItem", props: { checked: true } })),
  ],
  quote: [rule(/^> $/, () => ({ type: "quote" }))],
  codeBlock: [rule(/^```([\w#+.-]*)[ \n]$/, ([, language]) => ({ type: "codeBlock", props: { language: language || "text" } }))],
}
