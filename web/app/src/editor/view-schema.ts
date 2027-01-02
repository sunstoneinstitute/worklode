import { BlockNoteSchema, createBlockSpec, defaultBlockSpecs } from "@blocknote/core"
import { schema, styleSpecs } from "./schema"

// The body editor's schema as a page reads it. The block set and the content
// are the editor's; only what a reader sees differs: a heading carries its
// anchor as its id, Markdown the editor has no block for shows as the HTML the
// server rendered, and a mermaid block is drawn (diagrams.ts).

const { heading, source, callout } = schema.blockSpecs
// Not schema's: its node is built, and would keep the render replaced below
const { codeBlock } = defaultBlockSpecs

const viewHeading = createBlockSpec(heading.config, {
  render: (block) => {
    const dom = document.createElement(`h${block.props.level}`)
    if (block.props.anchor) dom.id = dom.dataset.anchor = block.props.anchor
    return { dom, contentDOM: dom }
  },
})

function fillHtml(dom: HTMLElement, html: string) {
  dom.innerHTML = html
  // One item of a list stands among the items the editor has blocks for (index.css)
  if (dom.childElementCount === 1 && dom.firstElementChild!.matches("ul, ol") && dom.firstElementChild!.childElementCount === 1) dom.classList.add("bn-item")
  for (const box of dom.querySelectorAll('li input[type="checkbox"]')) {
    const text = box.closest("li")!.cloneNode(true) as HTMLElement
    for (const nested of text.querySelectorAll("ul, ol")) nested.remove()
    box.ariaLabel = text.textContent!.replace(/\s+/g, " ").trim()
  }
  for (const table of dom.querySelectorAll("table")) {
    const box = document.createElement("div")
    box.className = "bn-table-box"
    table.replaceWith(box)
    box.append(table)
  }
}

// `html` is sanitised by the server (internal/mdrender), the only place it
// comes from. Blocks loaded without ?reading=true have none and show the source.
const viewSource = createBlockSpec(
  { ...source.config, propSchema: { ...source.config.propSchema, html: { default: "" } } },
  {
    render: (block) => {
      const dom = document.createElement("div")
      dom.className = block.props.html ? "bn-html" : "bn-source"
      if (block.props.html) fillHtml(dom, block.props.html)
      else dom.textContent = block.props.markdown
      // The diagrams are drawn into it after ProseMirror has rendered it
      return { dom, ignoreMutation: () => true }
    },
  },
)

const viewCallout = createBlockSpec(callout.config, {
  render: (block) => {
    const dom = document.createElement("div")
    dom.className = "bn-callout"
    dom.dataset.calloutKind = block.props.kind
    const label = document.createElement("span")
    label.className = "bn-callout-kind"
    label.contentEditable = "false"
    label.textContent = block.props.kind
    const contentDOM = document.createElement("div")
    dom.append(label, contentDOM)
    return { dom, contentDOM }
  },
})

/** Quarto writes a diagram's fence as ```{mermaid} */
const isMermaid = (language: string) => /^\{?mermaid\}?$/.test(language)

// A mermaid block keeps its code in the document, so selections and thread
// anchors count the same characters, and shows the drawing in its place.
type RenderCode = (this: unknown, block: { props: { language: string } }, editor: unknown) => { dom: HTMLElement; contentDOM?: HTMLElement }
const renderCode = codeBlock.implementation.render as unknown as RenderCode

const viewCodeBlock = {
  ...codeBlock,
  implementation: {
    ...codeBlock.implementation,
    render(this: unknown, ...[block, editor]: Parameters<RenderCode>) {
      const code = renderCode.call(this, block, editor)
      if (!isMermaid(block.props.language)) return code
      const dom = document.createElement("div")
      dom.className = "bn-diagram"
      const drawing = document.createElement("div")
      drawing.className = "bn-drawing"
      drawing.contentEditable = "false"
      dom.append(code.dom, drawing)
      return { ...code, dom, ignoreMutation: () => true }
    },
  },
} as unknown as typeof codeBlock

export const viewSchema = BlockNoteSchema.create({
  blockSpecs: { ...schema.blockSpecs, heading: viewHeading(), source: viewSource(), callout: viewCallout(), codeBlock: viewCodeBlock },
  styleSpecs,
})

/** What every read-only body editor is made with */
export const viewOptions = {
  schema: viewSchema,
  trailingBlock: false,
  // A link on a page opens in place, unlike one being edited
  links: { HTMLAttributes: { target: null, rel: "nofollow" } },
  domAttributes: { editor: { "aria-label": "Body", role: "document", tabindex: "-1" } },
}
