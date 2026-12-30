import type { components } from "@/api/schema"
import { TAKES_PARAGRAPH } from "./storable"

export type EditorBlock = components["schemas"]["EditorBlock"]
type Inline = components["schemas"]["InlineContent"]
type Cell = Inline[] | { content?: Inline[] }

// Compares the blocks a writer saw with the ones the server stored. What is
// not text does not count: empty paragraphs, spaces at the ends of a block's
// text and beside a line break, a style on a space, and a web address that is
// a link to itself.

type Char = { text: string; look: string }

const decoded = (href: string) => {
  try {
    return decodeURI(href)
  } catch {
    return href
  }
}

function chars(content: Inline[], href = ""): Char[] {
  return content.flatMap((run) => {
    if (run.type === "link") {
      const text = (run.content ?? []).map((r) => r.text ?? "").join("")
      const to = decoded(run.href ?? "")
      const own = [text, `http://${text}`, `mailto:${text}`].some((address) => decoded(address) === to)
      return chars(run.content ?? [], own ? "" : to)
    }
    const styles = Object.entries(run.styles ?? {})
      .filter(([, on]) => on)
      .map(([name]) => name)
      .sort()
      .join()
    return [...(run.text ?? "")].map((text) => ({ text, look: /\s/.test(text) ? "" : `${styles}|${href}` }))
  })
}

/** The text with a mark where its look changes, and no spaces that do not count */
function inline(content: Inline[]): string {
  let all = chars(content)
  const isEdge = (c: Char | undefined) => c === undefined || c.text === "\n"
  // A run of spaces counts between two characters of one line
  const keep = new Array<boolean>(all.length).fill(true)
  for (let i = 0; i < all.length; i++) {
    if (all[i].text !== " " && all[i].text !== "\t") continue
    let end = i
    while (all[end]?.text === " " || all[end]?.text === "\t") end++
    if (isEdge(all[i - 1]) || isEdge(all[end])) keep.fill(false, i, end)
    i = end - 1
  }
  all = all.filter((_, i) => keep[i])
  while (all[0]?.text === "\n") all.shift()
  while (all.at(-1)?.text === "\n") all.pop()
  let look = ""
  return all
    .map((c) => {
      if (c.look === look || !c.look) return c.text
      look = c.look
      return `\0${look}\0${c.text}`
    })
    .join("")
}

const cells = (content: { rows?: { cells?: Cell[] | null }[] | null }) =>
  (content.rows ?? []).map((row) => (row.cells ?? []).map((cell) => inline(Array.isArray(cell) ? cell : (cell.content ?? []))))

const PROPS: Record<string, (props: Record<string, unknown>) => unknown[]> = {
  heading: ({ level, anchor }) => [level, anchor || ""],
  checkListItem: ({ checked }) => [!!checked],
  codeBlock: ({ language }) => [language || "text"],
  image: ({ url, caption }) => [decoded(String(url ?? "")), String(caption ?? "").trim()],
  callout: ({ kind }) => [kind],
  source: ({ markdown }) => [String(markdown ?? "").trimEnd()],
}

interface Line {
  block: EditorBlock
  key: string
}

function lines(blocks: EditorBlock[], depth = 0): Line[] {
  const out: Line[] = []
  // The number shown on a numbered item, which goes on from the block right
  // above it. An empty paragraph there starts a new list.
  let number = 0
  for (const block of blocks) {
    const props = (block.props ?? {}) as Record<string, unknown>
    let children = block.children ?? []
    let content = block.content as Inline[] | { rows?: [] } | undefined
    if (TAKES_PARAGRAPH.has(block.type ?? "") && !(Array.isArray(content) && inline(content))) {
      // Its own line and its first paragraph are stored as one
      const [first, ...rest] = children.slice(children.findIndex((b) => b.type !== "paragraph" || b.children?.length || inline((b.content ?? []) as Inline[])))
      if (first?.type === "paragraph") {
        content = first.content as Inline[]
        children = [...(first.children ?? []), ...rest]
      }
    }
    // The server leaves out the content of a block that has none
    const runs = Array.isArray(content) ? content : []
    const text = block.type === "codeBlock" ? runs.map((r) => r.text ?? "").join("") : content && !Array.isArray(content) ? cells(content) : inline(runs)
    if (block.type !== "numberedListItem") number = 0
    else number = number ? number + 1 : Number(props.start) || 1
    if (block.type === "paragraph" && !text && !children.length) continue
    out.push({ block, key: JSON.stringify([depth, block.type, PROPS[block.type ?? ""]?.(props) ?? [number], text]) })
    out.push(...lines(children, depth + 1))
  }
  return out
}

/** The first block that a writer saw differently from what was stored, or null when all are the same */
export function firstDifference(shown: EditorBlock[], stored: EditorBlock[]): EditorBlock | null {
  const a = lines(shown)
  const b = lines(stored)
  let at = 0
  for (let i = 0; i < a.length; i++) {
    if (a[i].key === b[at]?.key) at++
    // A source block is stored as written, and reads back as the blocks its Markdown makes
    else if (a[i].block.type === "source") {
      const next = i + 1 < a.length ? b.findIndex((line, j) => j >= at && line.key === a[i + 1].key) : b.length
      if (next < 0) return a[i].block
      at = next
    } else return a[i].block
  }
  return b[at]?.block ?? null
}
