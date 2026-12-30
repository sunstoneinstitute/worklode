import type { Block, Inline, Run, Styles } from "./paste"

// Reads a clipboard's HTML as blocks that Markdown can store. All text that a
// browser would show comes through, in order; what it would show and no block
// holds (a picture that only this computer has) is counted in `left`.

const HIDDEN = new Set(["STYLE", "SCRIPT", "TITLE", "TEMPLATE", "HEAD", "META", "LINK", "SVG", "ANNOTATION", "COLGROUP", "NOSCRIPT"])
// prettier-ignore
const BLOCK = new Set([
  "ADDRESS", "ARTICLE", "ASIDE", "BODY", "CENTER", "DD", "DETAILS", "DIALOG", "DIV", "DL", "DT", "FIELDSET", "FIGCAPTION", "FIGURE", "FOOTER",
  "FORM", "HEADER", "HGROUP", "HTML", "LEGEND", "LI", "MAIN", "NAV", "OPTION", "P", "SEARCH", "SECTION", "SUMMARY", "TBODY", "TD", "TFOOT", "TH",
  "THEAD", "TR",
])
const STYLE_OF: Record<string, keyof Styles> = {
  ...{ B: "bold", STRONG: "bold", I: "italic", EM: "italic", CITE: "italic", VAR: "italic", DFN: "italic" },
  ...{ S: "strike", STRIKE: "strike", DEL: "strike", CODE: "code", KBD: "code", SAMP: "code", TT: "code" },
} as Record<string, keyof Styles>
const MEDIA = new Set(["VIDEO", "AUDIO", "IFRAME", "EMBED", "OBJECT"])

/** An address that opens a page or a file for someone else too */
export const isOnline = (url: string) => !/^(?:data|file|blob|cid|about|javascript|vbscript|[a-z]):/i.test(url.trim()) && url.trim() !== ""

interface Context {
  styles: Styles
  href?: string
  /** Whether each space and line end shows */
  pre: boolean
}

export interface Reading {
  blocks: Block[]
  /** Pictures that were left out */
  left: number
}

/** `spaces`: whether every space shows, as in HTML made from a writer's Markdown */
export function htmlToBlocks(html: string, { spaces = false, isValidLink }: { spaces?: boolean; isValidLink: (href: string) => boolean }): Reading {
  // A document of its own: nothing in it runs or loads
  const { body } = new DOMParser().parseFromString(html, "text/html")
  let left = 0

  function read(nodes: Iterable<Node>, start: Context): Block[] {
    const out: Block[] = []
    let line: Inline[] = []

    const lastRun = (): Run | undefined => {
      const last = line.at(-1)
      return last?.type === "link" ? last.content.at(-1) : last
    }
    function push(text: string, { styles, href }: Context) {
      if (!text) return
      const run: Run = { type: "text", text, styles }
      const last = line.at(-1)
      const link = href && isValidLink(href) ? href : undefined
      if (link && last?.type === "link" && last.href === link) last.content.push(run)
      else line.push(link ? { type: "link", href: link, content: [run] } : run)
    }
    function flush(block: Partial<Block> = {}) {
      const content = trim(line)
      line = []
      if (content.length) out.push({ type: "paragraph", ...block, content })
    }
    function blockOf(el: Element, context: Context) {
      flush()
      walkAll(el.childNodes, context)
      flush()
    }

    function walkAll(list: Iterable<Node>, context: Context) {
      for (const node of list) walk(node, context)
    }

    function walk(node: Node, context: Context) {
      if (node.nodeType === Node.TEXT_NODE) return text(node.nodeValue!, context)
      if (node.nodeType !== Node.ELEMENT_NODE) return
      const el = node as HTMLElement
      const tag = el.tagName.toUpperCase()
      if (HIDDEN.has(tag) || isHidden(el)) return
      switch (tag) {
        case "BR":
          return push("\n", { ...context, href: undefined })
        case "WBR":
          return
        case "HR":
          flush()
          out.push({ type: "source", props: { markdown: "---" } })
          return
        case "IMG":
          return image(el as HTMLImageElement, context)
        case "INPUT":
          if (/^(?:text|search|url|email|tel|number|submit|button)?$/.test(el.getAttribute("type") ?? "")) text(el.getAttribute("value") ?? "", context)
          return
        case "UL":
        case "OL":
        case "MENU":
        case "DIR":
          flush()
          out.push(...list(el, context))
          return
        case "TABLE":
          flush()
          return table(el as HTMLTableElement, context)
        case "PRE":
          flush()
          out.push(code(el))
          return
        case "BLOCKQUOTE":
          flush()
          for (const b of read(el.childNodes, context)) out.push(b.type === "paragraph" ? { ...b, type: "quote" } : b)
          return
      }
      if (MEDIA.has(tag)) {
        const src = el.getAttribute("src") ?? el.getAttribute("data") ?? el.querySelector("source")?.getAttribute("src") ?? ""
        flush()
        if (isOnline(src)) push(src, { ...context, href: src })
        else left++
        return flush()
      }
      const heading = /^H([1-6])$/.exec(tag)
      if (heading) {
        flush()
        // The type size and weight of a heading are its own, not a style
        const parts = read(el.childNodes, { ...context, styles: {} })
        for (const b of parts) {
          if (b.type !== "paragraph") out.push(b)
          else out.push({ ...b, type: "heading", props: { level: Number(heading[1]) }, content: withoutBold(b.content as Inline[]) })
        }
        return
      }
      const inner = styled(el, tag, context)
      const item = wordListItem(el)
      if (item) {
        flush()
        walkAll(el.childNodes, inner)
        const content = trim(line)
        line = []
        nest(out, { ...item.block, content }, item.level)
        return
      }
      if (BLOCK.has(tag)) return blockOf(el, inner)
      walkAll(el.childNodes, inner)
    }

    function text(value: string, context: Context) {
      if (context.pre) return push(value.replace(/\r\n?/g, "\n"), context)
      let shown = spaces ? value.replace(/[ \t]*[\r\n]+[ \t]*/g, " ") : value.replace(/[ \t\r\n\f]+/g, " ")
      const before = lastRun()?.text
      if (spaces ? before?.endsWith("\n") : before === undefined || /[ \n]$/.test(before)) shown = shown.replace(/^ /, "")
      push(shown, context)
    }

    function image(img: HTMLImageElement, context: Context) {
      const url = img.getAttribute("src")?.trim() ?? ""
      const alt = img.getAttribute("alt")?.trim() ?? ""
      if (!isOnline(url)) {
        // Mail and chat apps draw an emoji as a picture named by it
        if (/^\p{Extended_Pictographic}/u.test(alt)) push(alt, context)
        else left++
        return
      }
      flush()
      out.push({ type: "image", props: { url, caption: alt } })
    }

    function list(el: Element, context: Context): Block[] {
      const items: Block[] = []
      const ordered = el.tagName.toUpperCase() === "OL"
      let first = true
      let loose: Node[] = []
      // Text beside the items, and lists right in the list as some apps write them
      const flushLoose = () => {
        const found = read(loose, context)
        loose = []
        if (!found.length) return
        const parent = items.at(-1)
        if (parent && isItem(parent)) parent.children = [...(parent.children ?? []), ...found]
        else items.push(...found)
      }
      for (const child of el.childNodes) {
        if ((child as Element).tagName?.toUpperCase() !== "LI") {
          loose.push(child)
          continue
        }
        flushLoose()
        const li = child as HTMLElement
        if (isHidden(li)) continue
        const box = checkbox(li)
        const inner = styled(li, "LI", context)
        const [head, ...rest] = read(box?.box ? without(li, box.box) : li.childNodes, inner)
        const start = ordered && first ? Number(li.getAttribute("value") ?? el.getAttribute("start") ?? 1) : 1
        const item: Block = box
          ? { type: "checkListItem", props: { checked: box.checked } }
          : ordered
            ? { type: "numberedListItem", props: start > 1 ? { start } : {} }
            : { type: "bulletListItem" }
        first = false
        if (head?.type === "paragraph") items.push({ ...item, content: head.content, children: rest })
        else if (head) items.push({ ...item, content: [], children: [head, ...rest] })
      }
      flushLoose()
      return items
    }

    function table(el: HTMLTableElement, context: Context) {
      if (el.caption) blockOf(el.caption, context)
      const rows = [...el.rows].filter((row) => !isHidden(row))
      // One cell is a frame around text, or a cell copied from a spreadsheet
      if (rows.length === 1 && rows[0].cells.length === 1) return blockOf(rows[0].cells[0], context)
      const grid: Inline[][][] = rows.map(() => [])
      let width = 0
      rows.forEach((row, y) => {
        let x = 0
        for (const cell of row.cells) {
          while (grid[y][x]) x++
          const content = flatten(read(cell.childNodes, styled(cell, "TD", context)))
          const across = Math.min(Math.max(cell.colSpan, 1), 100)
          const down = cell.rowSpan === 0 ? rows.length : cell.rowSpan
          for (let dy = 0; dy < down && y + dy < rows.length; dy++) {
            for (let dx = 0; dx < across; dx++) grid[y + dy][x + dx] = dy || dx ? [] : content
          }
          x += across
        }
        width = Math.max(width, grid[y].length)
      })
      if (!width) return
      const cells = grid.map((row) => ({ cells: Array.from({ length: width }, (_, i) => row[i] ?? []) }))
      out.push({ type: "table", content: { type: "tableContent", headerRows: 1, rows: cells } })
    }

    walkAll(nodes, start)
    flush()
    return out
  }

  const blocks = read(body.childNodes, { styles: {}, pre: false })
  return { blocks, left }
}

const isHidden = (el: HTMLElement) =>
  el.hidden || el.style?.display === "none" || el.style?.visibility === "hidden" || /mso-hide:\s*all/i.test(el.getAttribute("style") ?? "")

const isItem = (b: Block) => /ListItem$/.test(b.type)

/** The styles that an element adds, by its tag or by CSS on it, as Word and Google Docs write them */
function styled(el: HTMLElement, tag: string, context: Context): Context {
  const styles = { ...context.styles }
  const own = STYLE_OF[tag]
  if (own) styles[own] = true
  const css = el.style
  if (css) {
    const weight = css.fontWeight
    if (/^(?:bold|bolder|[6-9]00)$/.test(weight)) styles.bold = true
    else if (/^(?:normal|[1-5]00)$/.test(weight)) delete styles.bold
    if (/^(?:italic|oblique)/.test(css.fontStyle)) styles.italic = true
    else if (css.fontStyle === "normal") delete styles.italic
    if (/line-through/.test(`${css.textDecoration} ${css.textDecorationLine}`)) styles.strike = true
  }
  const space = css?.whiteSpace
  return {
    styles,
    href: tag === "A" ? (el.getAttribute("href")?.trim() ?? context.href) : context.href,
    pre: space ? /^(?:pre|pre-wrap|pre-line|break-spaces)$/.test(space) : context.pre,
  }
}

function withoutBold(content: Inline[]): Inline[] {
  const runs = content.flatMap((c) => (c.type === "link" ? c.content : [c]))
  if (!runs.every((r) => r.styles.bold || !r.text.trim())) return content
  const plain = (r: Run): Run => {
    const { bold: _, ...styles } = r.styles
    return { ...r, styles }
  }
  return content.map((c) => (c.type === "link" ? { ...c, content: c.content.map(plain) } : plain(c)))
}

function checkbox(li: HTMLElement): { checked: boolean; box?: Element } | undefined {
  const input = li.querySelector('input[type="checkbox"]')
  if (input?.closest("li") === li) return { checked: input.hasAttribute("checked"), box: input }
  // Google Docs draws the box as a picture
  if (li.getAttribute("role") === "checkbox") return { checked: li.getAttribute("aria-checked") === "true", box: li.querySelector("img") ?? undefined }
  return undefined
}

function without(li: HTMLElement, box: Element) {
  box.remove()
  return li.childNodes
}

/** A list item as Word writes it: a paragraph whose CSS tells its level, with its bullet or number as text */
function wordListItem(el: HTMLElement): { level: number; block: Block } | undefined {
  const level = /mso-list:\s*l\d+\s+level(\d+)/i.exec(el.getAttribute("style") ?? "")?.[1]
  if (!level) return undefined
  const marker = [...el.querySelectorAll("[style]")].find((s) => /mso-list:\s*ignore/i.test(s.getAttribute("style")!))
  const label = marker?.textContent.replace(/\s/g, "") ?? ""
  marker?.remove()
  const number = /^\(?(\d+)[.)]?$/.exec(label)?.[1]
  // A letter or a roman numeral counts too, but "o" is a bullet
  const ordered = number || (/^\(?[a-z]+[.)]$/i.test(label) && label !== "o")
  const block: Block = ordered ? { type: "numberedListItem", props: Number(number) > 1 ? { start: Number(number) } : {} } : { type: "bulletListItem" }
  return { level: Number(level), block }
}

/** Adds a list item at its level, under the items before it */
function nest(out: Block[], item: Block, level: number) {
  let siblings = out
  for (let i = 1; i < level; i++) {
    const parent = siblings.at(-1)
    if (!parent || !isItem(parent)) break
    siblings = parent.children ??= []
  }
  siblings.push(item)
}

/** A `<pre>` as a code block. Some pages put each line in a block of its own. */
function code(pre: HTMLElement): Block {
  let text = ""
  const walk = (node: Node) => {
    if (node.nodeType === Node.TEXT_NODE) text += node.nodeValue
    if (node.nodeType !== Node.ELEMENT_NODE) return
    const el = node as HTMLElement
    const tag = el.tagName.toUpperCase()
    if (HIDDEN.has(tag) || isHidden(el)) return
    if (tag === "BR") text += "\n"
    const block = BLOCK.has(tag)
    if (block && text && !text.endsWith("\n")) text += "\n"
    el.childNodes.forEach(walk)
    if (block && !text.endsWith("\n")) text += "\n"
  }
  pre.childNodes.forEach(walk)
  const named = [pre, ...pre.querySelectorAll("code"), pre.parentElement!]
  let language = ""
  for (const el of named) {
    language ||= el.getAttribute("data-language") ?? /(?:^|\s)(?:language|lang|highlight-source)-([\w#+.-]+)/.exec(el.className)?.[1] ?? ""
  }
  return { type: "codeBlock", props: { language: codeLanguage(language) }, content: [{ type: "text", text: text.replace(/\r\n?/g, "\n").replace(/\n$/, ""), styles: {} }] }
}

/** What a code fence can name, or "text" */
export const codeLanguage = (name: string) => /^[\w#+.-]+/.exec(name.trim())?.[0] ?? "text"

/** The content without the line breaks and plain spaces at its ends, which no block keeps */
function trim(content: Inline[]): Inline[] {
  const runs = content.flatMap((c) => (c.type === "link" ? c.content : [c]))
  if (!runs.some((r) => /[^\s\u00a0]/.test(r.text))) return []
  for (const run of runs) {
    run.text = run.text.replace(/^[ \t\n]+/, "")
    if (run.text) break
  }
  for (const run of runs.toReversed()) {
    run.text = run.text.replace(/[ \t\n]+$/, "")
    if (run.text) break
  }
  return content.flatMap((c): Inline[] => {
    if (c.type === "text") return c.text ? [c] : []
    const kept = c.content.filter((r) => r.text)
    return kept.length ? [{ ...c, content: kept }] : []
  })
}

/** Blocks as the one line or, with line breaks, the few that a table cell holds */
export function flatten(blocks: Block[]): Inline[] {
  const lines: Inline[][] = []
  const add = (list: Block[]) => {
    for (const b of list) {
      const { url, caption, markdown } = b.props ?? {}
      if (b.type === "image") lines.push([{ type: "link", href: url as string, content: [{ type: "text", text: (caption || url) as string, styles: {} }] }])
      else if (b.type === "source") lines.push([{ type: "text", text: markdown as string, styles: {} }])
      else if (Array.isArray(b.content)) {
        if (b.content.length) lines.push(b.content)
      } else if (b.content) {
        for (const row of b.content.rows) lines.push(joined(row.cells, " "))
      }
      add(b.children ?? [])
    }
  }
  add(blocks)
  return joined(lines, "\n")
}

const joined = (parts: Inline[][], by: string): Inline[] =>
  parts.filter((p) => p.length).flatMap((p, i) => (i ? [{ type: "text", text: by, styles: {} } as Run, ...p] : p))
