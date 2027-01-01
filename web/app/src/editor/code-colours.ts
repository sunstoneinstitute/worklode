import type { Node } from "prosemirror-model"
import { Plugin } from "prosemirror-state"
import { Decoration, DecorationSet } from "prosemirror-view"
import type { components } from "@/api/schema"
import type { Blocks } from "./BodyEditor"

// The syntax colours of code blocks. The server finds them
// (internal/mdrender/highlight.go) and sends them beside each block. They show
// as decorations, so the document, and what a save writes, never holds them.

type Block = components["schemas"]["EditorBlock"]
type Colours = NonNullable<Block["colours"]>

const key = (language: unknown, code: string) => `${language ?? ""}\0${code}`

/** Every block's colours by its language and its text, which is how a block is found again in the document */
function collect(blocks: Block[], into: Map<string, Colours>) {
  for (const block of blocks) {
    const runs = Array.isArray(block.content) ? block.content : []
    if (block.colours?.length) into.set(key((block.props as { language?: string } | undefined)?.language, runs.map((run) => run.text ?? "").join("")), block.colours)
    if (block.children) collect(block.children, into)
  }
  return into
}

/**
 * Shows the colours that came with these blocks, loaded with `?as=blocks`. A
 * block being typed in keeps the colours of the words it had, and what is new in
 * it has none until the page loads again.
 */
export function codeColours(...bodies: Blocks[]): Plugin {
  const known = new Map<string, Colours>()
  for (const blocks of bodies) collect(blocks as Block[], known)
  const show = (doc: Node, shown: DecorationSet) => {
    const added: Decoration[] = []
    if (known.size)
      doc.descendants((node, pos) => {
        if (node.type.name === "codeBlock" && !shown.find(pos, pos + node.nodeSize).length)
          for (const { class: name, start = 0, end = 0 } of known.get(key(node.attrs.language, node.textContent)) ?? []) added.push(Decoration.inline(pos + 1 + start, pos + 1 + end, { class: `hl-${name}` }))
        return !node.isTextblock
      })
    return added.length ? shown.add(doc, added) : shown
  }
  const plugin: Plugin<DecorationSet> = new Plugin<DecorationSet>({
    state: {
      init: (_, state) => show(state.doc, DecorationSet.empty),
      apply: (tr, shown) => (tr.docChanged ? show(tr.doc, shown.map(tr.mapping, tr.doc)) : shown),
    },
    props: { decorations: (state) => plugin.getState(state) },
  })
  return plugin
}
