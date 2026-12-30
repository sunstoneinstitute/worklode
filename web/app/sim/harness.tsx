import { blockToNode } from "@blocknote/core"
import { SuggestionMenu } from "@blocknote/core/extensions"
import type { Node as PMNode } from "prosemirror-model"
import { EditorState, Selection } from "prosemirror-state"
import { useState } from "react"
import { flushSync } from "react-dom"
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
  /** The document an editor opened on these blocks starts with; throws where the app's does */
  docOf: (blocks: Blocks) => PMNode
  /** Shows or leaves out the fixed toolbar, which draws itself again on every key */
  toolbar: (on: boolean) => void
  /** The blocks a save sends: what BodyEditor last reported */
  current: () => Blocks
  unmount: () => void
}

/** `anchors`: whether a heading can have one, as in every body but a task's */
export async function mount(place: HTMLElement, anchors = true): Promise<Harness> {
  let current: Blocks = []
  let render: (toolbar: boolean) => void = () => {}
  const root = createRoot(place)
  const editor = await new Promise<BodyEditorInstance>((resolve) => {
    // The layout of EditBodyPage's own bar and field
    function Page({ toolbar }: { toolbar: boolean }) {
      const [mounted, setMounted] = useState<BodyEditorInstance | null>(null)
      return (
        <main className="flex flex-col gap-6 p-5">
          <div className="flex h-8 gap-2">
            <button id="save" type="button">
              Save
            </button>
            {toolbar && <BodyToolbar editor={mounted} disabled={false} />}
          </div>
          <BodyEditor
            blocks={NO_BLOCKS}
            anchors={anchors}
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
    render = (toolbar) => root.render(<Page toolbar={toolbar} />)
    render(true)
  })
  while (editor.headless) await new Promise((r) => setTimeout(r, 5))
  // As BlockNoteEditor's constructor reads `initialContent`
  const docOf = (blocks: Blocks) => {
    const { schema } = editor.prosemirrorState
    const nodes = (blocks.length ? blocks : EMPTY).map((b) => blockToNode(b as never, schema, editor.schema.styleSchema))
    const doc = schema.node("doc", null, schema.node("blockGroup", null, nodes))
    doc.check()
    return doc
  }
  return {
    editor,
    docOf,
    open(blocks) {
      const view = editor.prosemirrorView!
      const doc = docOf(blocks)
      // The menu's own closeMenu does nothing while the caret is in a code block
      editor.getExtension(SuggestionMenu)?.store.setState(undefined)
      view.updateState(EditorState.create({ doc, plugins: view.state.plugins, selection: Selection.atStart(doc) }))
      current = blocks
    },
    toolbar: (on) => flushSync(() => render(on)),
    current: () => current,
    unmount: () => root.unmount(),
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
  blocks?: Blocks
}

/** Saves what the editor holds, opens what was stored, and compares the two screens. Leaves the editor as it is. */
export async function check(h: Harness, api: ReturnType<typeof server>, subject: string): Promise<Outcome> {
  const before = shown(h.editor.prosemirrorState.doc)
  const sent = h.current()
  const saved = await api.save(sent, subject)
  if (!saved.ok) return { refused: saved.reason, before }
  let after: Shown[]
  try {
    after = shown(h.docOf(saved.blocks))
  } catch (e) {
    return { before, md: saved.md, wrong: { kind: "will not open again", before: "", after: (e as Error).message } }
  }
  let wrong = difference(before, after)
  if (wrong && before.some((b) => b.type === "source")) {
    // A source block says what its Markdown reads as, so a save may turn one into the blocks it spells
    wrong = difference(shown(h.docOf(await readSources(sent, api, subject))), after)
  }
  return { before, after, md: saved.md, blocks: saved.blocks, wrong: wrong ?? undefined }
}

async function readSources(blocks: Blocks, api: ReturnType<typeof server>, subject: string): Promise<Blocks> {
  const out: Blocks = []
  for (const b of blocks) {
    if (b.type === "source") out.push(...(await api.load(b.props?.markdown ?? "", subject)))
    else out.push(b.children?.length ? { ...b, children: await readSources(b.children as Blocks, api, subject) } : b)
  }
  return out
}
