import type { Node as PMNode } from "prosemirror-model"

// What a person sees of a body, read from the editor's own document, and how
// two of them differ. Nothing here comes from the Go converter it judges.
//
// Left out, because they are not text: empty paragraphs, spaces and tabs at
// the ends of a line, line breaks at the end of a block, column widths, the
// style of a space, and the link of an address to itself.

/** A line of text as [character, its marks] pairs, runs joined */
type Run = [text: string, marks: string]
export interface Shown {
  type: string
  depth: number
  props: Record<string, unknown>
  /** One entry per line; a table has one group of lines per cell */
  cells: Run[][][]
}

export interface Difference {
  /** text, break, block, number, prop:<name>, style:<name> or link */
  kind: string
  before: string
  after: string
}

const BLANK = /^[ \t]*$/

function marksOf(node: PMNode): string {
  return node.marks
    .map((m) => (m.type.name === "link" ? `link(${m.attrs.href})` : m.attrs.stringValue ? `${m.type.name}(${m.attrs.stringValue})` : m.type.name))
    .sort()
    .join(" ")
}

const lineText = (line: Run[]) => line.map((r) => r[0]).join("")

const LINK = /link\((.*?)\)(?= |$)/

/** An address that links to itself reads the same with and without the link */
function withoutOwnLinks(line: Run[]): Run[] {
  const out: Run[] = []
  for (let i = 0; i < line.length; ) {
    const href = LINK.exec(line[i][1])?.[1]
    let end = i + 1
    while (href !== undefined && end < line.length && LINK.exec(line[end][1])?.[1] === href) end++
    const run = line.slice(i, end)
    const text = lineText(run)
    const own = href !== undefined && [text, `http://${text}`, `mailto:${text}`].includes(href)
    out.push(...run.map(([t, m]): Run => [t, own ? m.replace(LINK, "").trim().replace(/ {2,}/g, " ") : m]))
    i = end
  }
  return out
}

function trimLine(line: Run[]): Run[] {
  const text = lineText(line)
  const start = text.length - text.replace(/^[ \t]+/, "").length
  const end = text.replace(/[ \t]+$/, "").length
  const out: Run[] = []
  let at = 0
  for (const [t, marks] of line) {
    const cut = t.slice(Math.max(start - at, 0), Math.max(end - at, 0))
    at += t.length
    if (cut) out.push([cut, marks])
  }
  return out
}

function lines(textblock: PMNode, exact: boolean): Run[][] {
  const out: Run[][] = [[]]
  textblock.forEach((node) => {
    if (node.isText && exact) out.at(-1)!.push([node.text!, marksOf(node)])
    else if (node.isText) {
      // A block that was code keeps its newlines, which show as line breaks
      const [first, ...rest] = node.text!.split("\n")
      out.at(-1)!.push([first, marksOf(node)])
      for (const text of rest) out.push([[text, marksOf(node)]])
    }
    else if (node.type.name === "hardBreak") out.push([])
    else out.at(-1)!.push([`<${node.type.name}>`, ""])
  })
  if (exact) return out
  const trimmed = out.map((line) => trimLine(withoutOwnLinks(line)))
  while (trimmed.length && !trimmed.at(-1)!.length) trimmed.pop()
  return trimmed
}

// Attributes that are a node's identity or layout, not something it says
const NOT_SHOWN = new Set(["id", "colwidth", "previewWidth", "start"])

function propsOf(node: PMNode): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const [name, value] of Object.entries(node.attrs)) {
    const fallback = (node.type.spec.attrs?.[name] as { default?: unknown } | undefined)?.default
    if (!NOT_SHOWN.has(name) && value !== fallback && value !== "" && value != null) out[name] = value
  }
  return out
}

/** The document as a person sees it, in reading order */
export function shown(doc: PMNode): Shown[] {
  const out: Shown[] = []
  const group = (node: PMNode, depth: number) => {
    let number = 0
    node.forEach((container) => {
      const content = container.firstChild!
      const children = container.childCount > 1 ? container.child(1) : null
      const type = content.type.name
      const props = { ...propsOf(container), ...propsOf(content) }
      number = type === "numberedListItem" ? (number ? number + 1 : (content.attrs.start ?? 1)) : 0
      if (number) props.number = number
      const cells: Run[][][] = []
      if (type === "table") {
        content.forEach((row, _offset, r) =>
          row.forEach((cell) => {
            if (cell.type.name === "tableHeader" && r === 0) props.headerRow = true
            else if (cell.type.name === "tableHeader") props.headerColumn = true
            for (const [k, v] of Object.entries(propsOf(cell))) props[`cell.${k}`] = v
            const text: Run[][] = []
            cell.forEach((p) => text.push(...lines(p, false)))
            cells.push(text)
          }),
        )
        props.columns = content.firstChild?.childCount
      } else if (type === "codeBlock") {
        cells.push(lines(content, true))
      } else if (type === "source") {
        cells.push(String(content.attrs.markdown).replace(/\n+$/, "").split("\n").map((l): Run[] => [[l, ""]]))
        delete props.markdown
      } else if (content.isTextblock) {
        cells.push(lines(content, false))
      } else if (props.url !== undefined || props.caption !== undefined) {
        cells.push([[[`${props.caption ?? ""}`, ""]]])
      }
      const empty = type === "paragraph" && !children && cells.every((c) => c.every((l) => BLANK.test(lineText(l))))
      if (!empty) out.push({ type, depth, props, cells })
      if (children) group(children, depth + 1)
    })
  }
  group(doc.firstChild!, 0)
  return out
}

/** Every line of text shown, blank ones left out */
export function textLines(blocks: Shown[]): string[] {
  return blocks.flatMap((b) => {
    const text = b.cells.flatMap((c) => c.map(lineText))
    if (b.type === "codeBlock") return text[0] ? [text.join("\n")] : []
    const kept = text.filter((l) => !BLANK.test(l))
    return b.props.anchor ? [...kept, `{#${b.props.anchor}}`] : kept
  })
}

// Style is compared per character that shows, so where a run ends does not matter
function styled(blocks: Shown[]): [char: string, marks: string][] {
  const out: [string, string][] = []
  for (const b of blocks) for (const c of b.cells) for (const l of c) for (const [t, m] of l) for (const ch of t) if (!/\s/.test(ch)) out.push([ch, m])
  return out
}

const at = <T,>(a: T[], b: T[], same: (x: T | undefined, y: T | undefined) => boolean) => {
  for (let i = 0; i < Math.max(a.length, b.length); i++) if (!same(a[i], b[i])) return i
  return -1
}

const around = (list: [string, string][], i: number) =>
  `${list.slice(Math.max(i - 12, 0), i + 12).map((c) => c[0]).join("")} [${list[i]?.[1] ?? "nothing"} at "${list[i]?.[0] ?? ""}"]`

/** The part of two lines where they differ, with a little before it */
function cut(a: string | undefined, b: string | undefined) {
  let i = 0
  while (a && b && i < a.length && a[i] === b[i]) i++
  const show = (s: string | undefined) => (s === undefined ? "(nothing)" : `${i > 20 ? "…" : ""}${s.slice(Math.max(i - 20, 0), i + 50)}`)
  return { before: show(a), after: show(b) }
}

/** The first way after differs from before, the worst kind first, or null */
export function difference(before: Shown[], after: Shown[]): Difference | null {
  const a = textLines(before)
  const b = textLines(after)
  let i = at(a, b, (x, y) => x === y)
  if (i >= 0) return { kind: "text", ...cut(a[i], b[i]) }
  const name = (s: Shown | undefined) => (s ? `${"  ".repeat(s.depth)}${s.type}` : "(nothing)")
  i = at(before, after, (x, y) => name(x) === name(y))
  if (i >= 0) return { kind: "block", before: name(before[i]), after: name(after[i]) }
  for (const [j, x] of before.entries()) {
    const y = after[j]
    for (const k of new Set([...Object.keys(x.props), ...Object.keys(y.props)])) {
      if (JSON.stringify(x.props[k]) === JSON.stringify(y.props[k])) continue
      return { kind: k === "number" ? k : `prop:${k}`, before: `${x.type} ${k}=${JSON.stringify(x.props[k])}`, after: `${y.type} ${k}=${JSON.stringify(y.props[k])}` }
    }
    const breaks = (s: Shown) => JSON.stringify(s.cells.map((c) => c.map(lineText)))
    if (breaks(x) !== breaks(y)) return { kind: "break", before: breaks(x), after: breaks(y) }
  }
  const c = styled(before)
  const d = styled(after)
  i = at(c, d, (x, y) => x?.[1] === y?.[1])
  if (i >= 0) {
    const was = new Set(c[i]?.[1].split(/ (?=\S)/) ?? [])
    const now = new Set(d[i]?.[1].split(/ (?=\S)/) ?? [])
    const mark = [...was].find((m) => m && !now.has(m)) ?? [...now].find((m) => m && !was.has(m)) ?? ""
    return { kind: mark.startsWith("link(") ? "link" : `style:${mark.split("(")[0]}`, before: around(c, i), after: around(d, i) }
  }
  return null
}
