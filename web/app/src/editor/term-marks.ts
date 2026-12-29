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

// The part of a group of text runs between two character positions, each run
// with the byte offset of its first character, without the style changes.
function cut(group: Run[], from: number, to: number): Run[] {
  let at = 0
  return group.flatMap((run) => {
    const text = run.text ?? ""
    const start = Math.max(from - at, 0)
    const end = Math.min(to - at, text.length)
    at += text.length
    if (start >= end || text === STYLE_CHANGE) return []
    return [{ ...run, text: text.slice(start, end), offset: (run.offset ?? 0) + utf8.encode(text.slice(0, start)).length }]
  })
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
    let at = 0
    for (const m of text.matchAll(MARK)) {
      const [from, to] = (m.indices![2] ?? m.indices![1])!
      const content = cut(group, from, to)
      if (!content.length) continue
      out.push(...cut(group, at, m.index), {
        type: "link",
        href: `/projects/${encodeURIComponent(projectId)}/term/${encodeURIComponent(termSlug(m[1]))}`,
        content,
        offset: content[0].offset,
      })
      at = m.index + m[0].length
    }
    out.push(...(at ? cut(group, at, text.length) : group.filter((r) => r.text !== STYLE_CHANGE)))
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
