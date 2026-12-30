import { blockToNode } from "@blocknote/core"
import { EditorState, Selection } from "prosemirror-state"
import { useState } from "react"
import { createRoot } from "react-dom/client"
import { type Blocks, BodyEditor, type BodyEditorInstance } from "@/editor/BodyEditor"
import { BodyToolbar } from "@/editor/BodyToolbar"
import { type Difference, type Shown, difference, shown } from "./shown"

// The app's own editor and toolbar on a page of their own, and what the
// simulators do with them: open a body, save it, and open what was saved.

export interface Harness {
  editor: BodyEditorInstance
  /** Shows other blocks as a freshly opened page would, without mounting again */
  open: (blocks: Blocks) => void
  /** The blocks a save sends: what BodyEditor last reported */
  current: () => Blocks
}

export async function mount(root: HTMLElement): Promise<Harness> {
  let current: Blocks = []
  const editor = await new Promise<BodyEditorInstance>((resolve) => {
    // The layout of EditBodyPage's own bar and field
    function Page() {
      const [mounted, setMounted] = useState<BodyEditorInstance | null>(null)
      return (
        <main className="flex flex-col gap-6 p-5">
          <BodyToolbar editor={mounted} disabled={false} />
          <BodyEditor
            blocks={NO_BLOCKS}
            onEditor={(e) => {
              setMounted(e)
              if (e) resolve(e)
            }}
            onChange={(blocks) => {
              current = blocks as Blocks
            }}
          />
        </main>
      )
    }
    createRoot(root).render(<Page />)
  })
  while (editor.headless) await new Promise((r) => setTimeout(r, 5))
  return {
    editor,
    open(blocks) {
      const view = editor.prosemirrorView!
      const { schema, plugins } = view.state
      const nodes = (blocks.length ? blocks : EMPTY).map((b) => blockToNode(b as never, schema, editor.schema.styleSchema))
      const doc = schema.node("doc", null, schema.node("blockGroup", null, nodes))
      doc.check()
      view.updateState(EditorState.create({ doc, plugins, selection: Selection.atStart(doc) }))
      current = blocks
    },
    current: () => current,
  }
}

const NO_BLOCKS: Blocks = []
const EMPTY = [{ type: "paragraph" }] as Blocks

export type Saved = { ok: true; md: string; blocks: Blocks } | { ok: false; reason: string }

async function post(url: string, body: unknown) {
  const response = await fetch(url, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) })
  return { ok: response.ok, data: await response.json() }
}

/** The server's half: bodysave, at `base` */
export function server(base: string) {
  return {
    load: async (md: string, subject: string) => ((await post(`${base}/load`, { md, subject })).data.blocks ?? []) as Blocks,
    save: async (blocks: Blocks, subject: string): Promise<Saved> => {
      const { ok, data } = await post(`${base}/save`, { blocks, subject })
      return ok ? { ok, md: data.md ?? "", blocks: data.blocks ?? [] } : { ok, reason: data.error }
    },
  }
}

export interface Outcome {
  refused?: string
  wrong?: Difference
  before: Shown[]
  after?: Shown[]
  md?: string
}

/** Saves what the editor holds, opens what was stored, and compares the two screens */
export async function saveAndReopen(h: Harness, api: ReturnType<typeof server>, subject: string): Promise<Outcome> {
  const before = shown(h.editor.prosemirrorState.doc)
  const sent = h.current()
  const saved = await api.save(sent, subject)
  if (!saved.ok) return { refused: saved.reason, before }
  h.open(saved.blocks)
  const after = shown(h.editor.prosemirrorState.doc)
  let wrong = difference(before, after)
  if (wrong && before.some((b) => b.type === "source")) {
    // A source block says what its Markdown reads as, so a save may turn one into the blocks it spells
    h.open(await readSources(sent, api, subject))
    wrong = difference(shown(h.editor.prosemirrorState.doc), after)
  }
  return { before, after, md: saved.md, wrong: wrong ?? undefined }
}

async function readSources(blocks: Blocks, api: ReturnType<typeof server>, subject: string): Promise<Blocks> {
  const out: Blocks = []
  for (const b of blocks) {
    if (b.type === "source") out.push(...(await api.load(b.props?.markdown ?? "", subject)))
    else out.push(b.children?.length ? { ...b, children: await readSources(b.children as Blocks, api, subject) } : b)
  }
  return out
}
