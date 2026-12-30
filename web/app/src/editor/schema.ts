import {
  BlockNoteSchema,
  type ExtensionFactoryInstance,
  type PropSchema,
  createBlockSpec,
  createStyleSpecFromTipTapMark,
  defaultBlockSpecs,
  defaultStyleSpecs,
} from "@blocknote/core"

import { blockInputRules, inlineInputRules } from "./input-rules"

// The body editor's schema: exactly the block set of WL-REQ-1871, with a slot
// for exactly what a Markdown body stores. A colour, an alignment, an
// underline, an image's width or a toggle has nowhere to go, so no paste, undo,
// drag or shortcut can put in a style that a save would drop.

const levels = [1, 2, 3, 4, 5, 6] as const

/** Enter and Shift+Enter in a heading, which is one line of Markdown, and in a callout, whose children stay its own when Enter splits its first line */
export const keyboard = {
  heading: { shiftEnter: "same-as-enter" },
  callout: { enter: "into-children", emptyChildEnter: "exit-at-end" },
} as const

// The default heading with an `anchor` prop for `## Title {#id}`. Toggle
// headings are left out with the rest of the toggle blocks.
const heading = createBlockSpec(
  {
    type: "heading",
    propSchema: { level: { default: 1, values: levels }, anchor: { default: "" } },
    content: "inline",
  },
  {
    experimental_keyboard: keyboard.heading,
    parse: (el) => (/^H[1-6]$/.test(el.tagName) ? { level: Number(el.tagName[1]) as (typeof levels)[number] } : undefined),
    render: (block) => {
      const dom = document.createElement(`h${block.props.level}`)
      return { dom, contentDOM: dom }
    },
  },
)

// Markdown outside WL-REQ-1871's list, kept verbatim and edited as plain text.
const source = createBlockSpec(
  { type: "source", propSchema: { markdown: { default: "" } }, content: "none" },
  {
    render: (block, editor) => {
      const dom = document.createElement("textarea")
      dom.className = "font-mono w-full"
      dom.spellcheck = false
      dom.value = block.props.markdown
      dom.addEventListener("input", () => editor.updateBlock(block, { props: { markdown: dom.value } }))
      return { dom }
    },
  },
)

// A Quarto callout (`::: {.callout-note}`); its children nest under it.
const callout = createBlockSpec(
  {
    type: "callout",
    propSchema: { kind: { default: "note", values: ["note", "warning", "important", "tip", "caution"] } },
    content: "inline",
  },
  {
    experimental_keyboard: keyboard.callout,
    render: (block) => {
      const dom = document.createElement("div")
      dom.dataset.calloutKind = block.props.kind
      return { dom, contentDOM: dom }
    },
  },
)

// An image is its address and a caption, `![caption](url)`: no width, no
// alignment. A pasted image's alt text is its caption, so that it shows.
const image = createBlockSpec(
  { type: "image", propSchema: { url: { default: "" }, caption: { default: "" } }, content: "none" },
  {
    parse: (el) => {
      if (el.tagName === "IMG" ? el.closest("figure") : el.tagName !== "FIGURE") return undefined
      const img = el.tagName === "IMG" ? el : el.querySelector("img")
      if (!img) return undefined
      const caption = el.querySelector("figcaption")?.textContent || img.getAttribute("alt") || ""
      return { url: img.getAttribute("src") ?? "", caption: caption.replace(/\s+/g, " ").trim() }
    },
    render: (block) => ({ dom: imageElement(block.props) }),
    toExternalHTML: (block) => ({ dom: imageElement(block.props) }),
  },
)

function imageElement({ url, caption }: { url: string; caption: string }) {
  const img = document.createElement("img")
  img.src = url
  img.alt = caption
  return img
}

type Style = "bold" | "italic" | "strike" | "code"

// Without BlockNote's own input rules: see input-rules.ts.
const style = (name: Style, extend: { excludes?: string } = {}) =>
  createStyleSpecFromTipTapMark(
    defaultStyleSpecs[name].implementation.mark.extend({ ...extend, addInputRules: () => inlineInputRules(name) }),
    "boolean",
  )

export const styleSpecs = {
  bold: style("bold"),
  italic: style("italic"),
  strike: style("strike"),
  // BlockNote's code mark excludes every other one, and it throws on a run of
  // code that is also a link's text, bold, italic or struck.
  code: style("code", { excludes: "" }),
}

interface Spec {
  config: { type: string; propSchema: PropSchema }
  extensions?: unknown[]
}

/** A default block with only these props, and our input rules in place of its own */
function storable<S extends Spec, const P extends PropSchema>(spec: S, propSchema: P) {
  const rules = blockInputRules[spec.config.type]
  return {
    ...spec,
    config: { ...spec.config, propSchema },
    extensions: (spec.extensions as ExtensionFactoryInstance[] | undefined)?.map(
      (create): ExtensionFactoryInstance =>
        (ctx) => {
          const extension = create(ctx)
          return extension.inputRules ? { ...extension, inputRules: rules ?? [] } : extension
        },
    ),
  } as Omit<S, "config"> & { config: Omit<S["config"], "propSchema"> & { propSchema: P } }
}

const { paragraph, bulletListItem, numberedListItem, checkListItem, table, codeBlock, quote } = defaultBlockSpecs

// The specs as they are before a schema takes them: a schema made from
// another's specs loses their keyboard settings, and Enter then ends a list
export const blockSpecs = {
  paragraph: storable(paragraph, {}),
  heading: heading(),
  bulletListItem: storable(bulletListItem, {}),
  numberedListItem: storable(numberedListItem, { start: { default: undefined, type: "number" } }),
  checkListItem: storable(checkListItem, { checked: { default: false, type: "boolean" } }),
  table: storable(table, {}),
  codeBlock: storable(codeBlock, { language: { default: "text" } }),
  quote: storable(quote, {}),
  image: image(),
  source: source(),
  callout: callout(),
}

export const schema = BlockNoteSchema.create({ blockSpecs, styleSpecs })
