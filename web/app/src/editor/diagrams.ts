import type { Mermaid } from "mermaid"

// Draws the mermaid blocks of a body (view-schema.ts) in the app's palette.
//
// The server's policy refuses the <style> element and the style attributes
// mermaid writes, both while it measures the labels and in the SVG it returns.
// Without them every shape is black and the labels overlap. A constructed
// CSSStyleSheet and element.style are not policed, so the same rules go through
// those (WL-REQ-1304).

const sheets = new WeakMap<Element, CSSStyleSheet[]>()
let serial = 0

const token = (cs: CSSStyleDeclaration, name: string) => cs.getPropertyValue(name).trim()

// Mermaid computes shades from its colours, so it needs plain ones: a
// color-mix() token is resolved by painting it.
function plainColor(value: string) {
  const canvas = document.createElement("canvas")
  canvas.width = canvas.height = 1
  const ctx = canvas.getContext("2d")
  if (!ctx) return value
  ctx.fillStyle = value
  ctx.fillRect(0, 0, 1, 1)
  const [r, g, b] = ctx.getImageData(0, 0, 1, 1).data
  return `rgb(${r}, ${g}, ${b})`
}

function themeVariables() {
  const cs = getComputedStyle(document.documentElement)
  const body = getComputedStyle(document.body)
  const color = (name: string) => plainColor(token(cs, name))
  const text = color("--color-text-primary")
  const surface = color("--color-surface")
  const line = color("--color-highlight")
  const background = color("--color-background")
  return {
    background, mainBkg: surface, nodeBorder: line, clusterBkg: background, clusterBorder: line,
    fontFamily: body.fontFamily, fontSize: "14px",
    primaryColor: surface, primaryBorderColor: line, primaryTextColor: text,
    secondaryColor: background, secondaryBorderColor: line, secondaryTextColor: text,
    tertiaryColor: background, tertiaryBorderColor: line, tertiaryTextColor: text,
    nodeTextColor: text, textColor: text, titleColor: text, lineColor: text, edgeLabelBackground: background,
    noteBkgColor: surface, noteBorderColor: line, noteTextColor: text,
  }
}

const adopt = (own: CSSStyleSheet[]) => (document.adoptedStyleSheets = [...document.adoptedStyleSheets, ...own])
const unadopt = (own: CSSStyleSheet[]) => (document.adoptedStyleSheets = document.adoptedStyleSheets.filter((s) => !own.includes(s)))

function sheetOf(css: string) {
  const sheet = new CSSStyleSheet()
  sheet.replaceSync(css)
  return sheet
}

/**
 * Renders a diagram to its SVG and the stylesheets it needs, which apply while
 * mermaid measures too. Mermaid builds its SVG inside `stage`, so the element
 * that is to take the <style> can be given one that hands it over instead.
 */
async function render(mermaid: Mermaid, id: string, code: string) {
  const own: CSSStyleSheet[] = []
  const stage = document.createElement("div")
  Object.assign(stage.style, { position: "fixed", top: "0", left: "0", width: "100%", height: "0", overflow: "hidden", visibility: "hidden" })
  const watch = (el: Element) => {
    const take = <T extends Node>(add: (node: T) => T) => (node: T) => {
      if (node instanceof HTMLStyleElement || node instanceof SVGStyleElement) {
        const sheet = sheetOf(node.textContent ?? "")
        own.push(sheet)
        adopt([sheet])
        return node
      }
      // The stage holds a <div>, and that one the <svg>
      if (node instanceof HTMLDivElement || node instanceof SVGSVGElement) watch(node)
      return add(node)
    }
    const { insertBefore, appendChild } = el
    el.insertBefore = ((node: Node, before: Node | null) => take((n) => insertBefore.call(el, n, before))(node)) as typeof insertBefore
    el.appendChild = take((n) => appendChild.call(el, n)) as typeof appendChild
  }
  watch(stage)
  document.body.append(stage)
  const { setAttribute } = Element.prototype
  Element.prototype.setAttribute = function (this: Element, name: string, value: string) {
    if (name === "style" && "style" in this) (this as HTMLElement).style.cssText = value
    else setAttribute.call(this, name, value)
  }
  try {
    const { svg } = await mermaid.render(id, code, stage)
    // Parsed apart from the page, whose policy would refuse its style attributes
    const drawing = document.importNode(new DOMParser().parseFromString(svg, "text/html").body, true)
    return { drawing, own }
  } catch (error) {
    unadopt(own)
    throw error
  } finally {
    Element.prototype.setAttribute = setAttribute
    stage.remove()
  }
}

function dropStyles(el: Element) {
  const old = sheets.get(el)
  if (old?.length) unadopt(old)
  sheets.delete(el)
}

// mermaid.initialize is global, so drawings run one after another
let queue: Promise<unknown> = Promise.resolve()

async function draw(mermaid: Mermaid, target: HTMLElement, code: string) {
  const id = `diagram-${++serial}`
  try {
    // securityLevel is pinned: a body's label markup is never trusted
    mermaid.initialize({ startOnLoad: false, securityLevel: "strict", theme: "base", themeVariables: themeVariables(), suppressErrorRendering: true })
    const { drawing, own } = await render(mermaid, id, code)
    dropStyles(target)
    sheets.set(target, own)
    target.replaceChildren(...drawing.childNodes)
    target.dataset.state = "drawn"
  } catch {
    dropStyles(target)
    target.textContent = "This diagram has a mistake in its source, so it is shown as text."
    target.dataset.state = "failed"
  }
}

/**
 * Draws every diagram inside `root` and returns the cleanup. Loads mermaid
 * only when there is one. Call it again when the theme changes.
 */
export function drawDiagrams(root: ParentNode): () => void {
  // A diagram whose words changed (body-diff.ts) stays as its code, where the changes show
  const targets = [...root.querySelectorAll<HTMLElement>(".bn-diagram:not(:has(ins, del))")].map((el) => ({
    target: el.querySelector<HTMLElement>(".bn-drawing")!,
    code: el.querySelector("code")?.textContent ?? "",
  }))
  // The server marks a diagram inside a source block's HTML like this
  for (const el of root.querySelectorAll<HTMLElement>(".bn-html pre.mermaid")) {
    el.dataset.code ??= el.textContent
    targets.push({ target: el, code: el.dataset.code })
  }
  if (!targets.length) return () => {}
  let live = true
  queue = queue.then(async () => {
    if (!live) return
    const { default: mermaid } = await import("mermaid")
    for (const { target, code } of targets) if (live) await draw(mermaid, target, code)
  })
  return () => {
    live = false
    for (const { target } of targets) dropStyles(target)
  }
}
