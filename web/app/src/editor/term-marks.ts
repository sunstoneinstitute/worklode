import type { components } from "@/api/schema"

// Term marks (WL-REQ-1640): `[[<term>]]`, or `[[<term>|<shown text>]]`. The
// grammar is internal/designdoc's FindTermMarks. The shown text may be styled;
// a style change inside the term or between two brackets makes no mark.

type Block = components["schemas"]["EditorBlock"]
type Run = components["schemas"]["InlineContent"]
type TableCell = Run[] | { content?: Run[] }
type TableContent = { rows?: { cells?: TableCell[] }[] }

// Stands where Markdown has the delimiter between two styles
const STYLE_CHANGE = "\uFFFF"

const MARK = /(?<!\\)\[\[[ \t]*([^[\]|\\\s\uFFFF](?:[^[\]|\\\n\uFFFF]*[^[\]|\\\s\uFFFF])?)[ \t]*(?:\|[ \t]*([^[\]|\\\s]|[^[\]|\s][^[\]|\n]*[^[\]|\\\s])[ \t]*)?\]\](?!\()/dgu

/** A term's slug, as internal/designdoc's TermSlug makes it */
export const termSlug = (term: string) =>
  term
    .toLowerCase()
    .replace(/[^\p{L}\p{Nd}]+/gu, "-")
    .replace(/^-|-$/g, "")

const utf8 = new TextEncoder()
const canHoldMark = (run: Run) => run.type === "text" && !run.styles?.code
const sameStyles = (a: Run, b: Run) => JSON.stringify(a.styles ?? {}) === JSON.stringify(b.styles ?? {})

// Reads a group of text runs from its start: each call returns the part up to
// a character position, each run with the byte offset of its first character,
// without the style changes.
function reader(group: Run[]) {
  let at = 0
  let run = 0
  let chars = 0 // read of group[run]
  let bytes = 0
  return (to: number): Run[] => {
    const out: Run[] = []
    while (at < to) {
      const text = group[run].text ?? ""
      const part = text.slice(chars, chars + to - at)
      if (part && text !== STYLE_CHANGE) out.push({ ...group[run], text: part, offset: (group[run].offset ?? 0) + bytes })
      at += part.length
      chars += part.length
      bytes += utf8.encode(part).length
      if (chars === text.length) {
        run++
        chars = bytes = 0
      }
    }
    return out
  }
}

function linkRuns(runs: Run[], projectId: string): Run[] {
  const out: Run[] = []
  for (let i = 0; i < runs.length; ) {
    const first = runs[i]
    if (!canHoldMark(first)) {
      out.push(first)
      i++
      continue
    }
    // An escape or a style in the Markdown splits a run, so a mark can span several
    const group = [first]
    for (i++; i < runs.length && canHoldMark(runs[i]); i++) {
      if (!sameStyles(runs[i - 1], runs[i])) group.push({ type: "text", text: STYLE_CHANGE })
      group.push(runs[i])
    }
    const text = group.map((r) => r.text ?? "").join("")
    const read = reader(group)
    let marks = 0
    for (const m of text.matchAll(MARK)) {
      marks++
      const [from, to] = (m.indices![2] ?? m.indices![1])!
      out.push(...read(m.index))
      const before = read(from)
      const content = read(to)
      const after = read(m.index + m[0].length)
      if (content.length)
        out.push({
          type: "link",
          href: `/projects/${encodeURIComponent(projectId)}/term/${encodeURIComponent(termSlug(m[1]))}`,
          content,
          offset: content[0].offset,
        })
      else out.push(...before, ...after)
    }
    out.push(...(marks ? read(text.length) : group.filter((r) => r.text !== STYLE_CHANGE)))
  }
  return out
}

/** Blocks with each term mark as its shown text, linked to the term's page in the project. For reading only: the marks are gone. */
export function linkTerms(blocks: Block[], projectId: string): Block[] {
  return blocks.map((block) => {
    let content = block.content as Run[] | TableContent | undefined
    if (block.type === "codeBlock") return block
    if (Array.isArray(content)) content = linkRuns(content, projectId)
    else if (content?.rows)
      content = {
        ...content,
        rows: content.rows.map((row) => ({
          ...row,
          cells: row.cells?.map((c) => (Array.isArray(c) ? linkRuns(c, projectId) : { ...c, content: linkRuns(c.content ?? [], projectId) })),
        })),
      }
    return { ...block, content, ...(block.children ? { children: linkTerms(block.children, projectId) } : {}) } as Block
  })
}
