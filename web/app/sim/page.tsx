import { createRoot } from "react-dom/client"
import "@/index.css"
import { type Blocks, BodyEditor, type BodyEditorInstance } from "@/editor/BodyEditor"
import { ACTIONS, type Input, Missed, Swallowed, WEIGHTS } from "./actions"
import { type Harness, check, mount, server } from "./harness"
import { type Random, random } from "./random"
import { difference, shown } from "./shown"
import { SMALL_DOCS } from "./text"

// The page browser.mjs drives. It holds the app's editor, picks a body and
// edits from a seed, hands the input to send back through the driver, and
// checks the save. Everything a session does follows from its Spec.

export interface Spec {
  seed: number
  /** Numbers of the actions to leave out, when shrinking */
  skip?: number[]
  /** Numbers of the top-level blocks to keep, when shrinking */
  blocks?: number[]
  /** Save after every action and stop at the first that goes wrong */
  every?: boolean
}

export interface Problem {
  kind: string
  before: string
  after: string
}

export interface Result {
  seed: number
  body: string
  blockCount: number
  /** Which actions ran, in order, and what each did */
  actions: string[]
  said: string[][]
  problems: Problem[]
  refused?: string
  /** Actions that could not be done, and why */
  missed: string[]
  markdown?: string
}

export interface Settings {
  minActions: number
  maxActions: number
  /** The share of sessions that also open the saved body in a second, newly mounted editor */
  remount: number
  /** The share of sessions on a whole body; the others take a few of its blocks */
  whole: number
  weights?: Record<string, number>
}

const api = server("")
const errors: { message: string; stack: string }[] = []
const failed = (message: string, error: unknown) => errors.push({ message: message.replace(/[0-9a-f]{8}-[0-9a-f-]{27}/g, "…"), stack: String((error as Error)?.stack ?? "") })
// The browser reports a ResizeObserver loop as an error; it is a skipped layout round, not a fault
addEventListener("error", (e) => e.message.startsWith("ResizeObserver loop") || failed(e.message, e.error))
addEventListener("unhandledrejection", (e) => failed(String(e.reason?.message ?? e.reason), e.reason))

// A click on a link opens it in a new tab, which nothing here needs
window.open = () => null

// ProseMirror groups undo steps by the time between edits. A clock that moves
// with the input makes undo the same in every replay.
let clock = 1_750_000_000_000
Date.now = () => clock
addEventListener("keydown", () => (clock += 60), { capture: true })
// Two clicks in one place are a double click only when they are meant as one
addEventListener("mousedown", (e) => (clock += e.detail > 1 ? 100 : 600), { capture: true })

let harness: Harness
let task: boolean | undefined
let names: string[] = []
const cache = new Map<string, { blocks: Blocks; subject: string }>()

async function body(name: string): Promise<{ blocks: Blocks; subject: string }> {
  let entry = cache.get(name)
  if (!entry) {
    const small = /^small-(\d+)$/.exec(name)
    const { md, subject } = small ? { md: SMALL_DOCS[Number(small[1])], subject: "rule" } : await (await fetch(`/md?name=${encodeURIComponent(name)}`)).json()
    const as = task ? "task" : subject === "task" ? "rule" : subject
    entry = { blocks: await api.load(md ?? "", as), subject: as }
    cache.set(name, entry)
  }
  return entry
}

/** One batch of seeds in five edits task bodies, where a heading has no anchor. The editor is mounted for one or the other. */
const isTask = (seed: number) => Math.floor((seed - 1) / 50) % 5 === 4

async function mountFor(seed: number) {
  if (task === isTask(seed)) return
  task = isTask(seed)
  harness?.unmount()
  harness = await mount(document.getElementById("root")!, !task)
  cache.clear()
}

const TOOLBAR = /toolbar (block|on|link|table)|by toolbar/

async function pickBody(r: Random, settings: Settings) {
  const small = r.chance(names.length ? 0.35 : 1)
  const name = small ? `small-${r.below(SMALL_DOCS.length)}` : r.pick(names)
  const { blocks, subject } = await body(name)
  if (small || r.chance(settings.whole)) return { name, blocks, subject }
  const from = r.below(blocks.length)
  return { name, blocks: blocks.slice(from, from + 1 + r.below(5)), subject }
}

const overlay = () => document.querySelector('[role="dialog"], [role="menu"], [role="listbox"], .bn-suggestion-menu, .bn-grid-suggestion-menu')

/** The letters the page paints, without the editor's own labels */
function painted(): string {
  let out = ""
  for (const el of harness.editor.prosemirrorView!.dom.querySelectorAll(".bn-inline-content, td p, th p")) out += el.textContent
  return out.replace(/[\s\ufeff\u200b]/g, "")
}

async function remounted(blocks: Blocks) {
  const place = document.body.appendChild(document.createElement("div"))
  const root = createRoot(place)
  try {
    const editor = await new Promise<BodyEditorInstance>((resolve) =>
      root.render(<BodyEditor blocks={blocks} anchors={!task} onChange={() => {}} onEditor={(e) => e && resolve(e)} />),
    )
    while (editor.headless) await new Promise((r) => setTimeout(r, 2))
    return shown(editor.prosemirrorState.doc)
  } finally {
    root.unmount()
    place.remove()
  }
}

async function* session(spec: Spec, settings: Settings): AsyncGenerator<Input[], Result, void> {
  await mountFor(spec.seed)
  const r = random(spec.seed)
  const picked = await pickBody(r, settings)
  const blocks = spec.blocks ? picked.blocks.filter((_, i) => spec.blocks!.includes(i)) : picked.blocks
  const result: Result = { seed: spec.seed, body: picked.name, blockCount: picked.blocks.length, actions: [], said: [], problems: [], missed: [] }
  errors.length = 0
  const count = settings.minActions + r.below(settings.maxActions - settings.minActions + 1)
  // Each action has its own random numbers, so leaving one out leaves the others alike
  const plan = Array.from({ length: count }, (_, i) => {
    const own = random(spec.seed * 31 + i * 7919 + 1)
    return { own, kind: own.weighted(settings.weights ?? WEIGHTS) }
  })
  harness.toolbar(r.chance(0.05) || plan.some(({ kind }) => TOOLBAR.test(kind)))
  try {
    harness.open(blocks)
  } catch (e) {
    result.problems.push({ kind: "will not open", before: "", after: (e as Error).message })
    return result
  }
  const remount = r.chance(settings.remount)
  const finish = async function* (): AsyncGenerator<Input[], void, void> {
    // The two ways to save: Ctrl+S, or the page's button, which takes the focus
    if (overlay()) yield [{ key: "Escape" }]
    const button = document.getElementById("save")!
    const { left, top, width, height } = button.getBoundingClientRect()
    if (r.chance(0.5) || top < 0) yield [{ key: "Control" }]
    else yield [{ click: [left + width / 2, top + height / 2] }]
    const outcome = await check(harness, api, picked.subject)
    result.refused = outcome.refused
    result.markdown = outcome.md
    if (outcome.wrong) result.problems.push(outcome.wrong)
    const { doc } = harness.editor.prosemirrorState
    let text = ""
    doc.descendants((n) => {
      if (n.isText) text += n.text
    })
    if (painted() !== text.replace(/[\s\ufeff\u200b]/g, "")) result.problems.push({ kind: "page and document differ", before: painted().slice(0, 200), after: text.slice(0, 200) })
    if (remount && outcome.after && outcome.blocks) {
      const wrong = difference(outcome.after, await remounted(outcome.blocks))
      if (wrong) result.problems.push({ ...wrong, kind: `opens differently: ${wrong.kind}` })
    }
    for (const e of errors.splice(0)) {
      const kind = `threw: ${e.message.slice(0, 80)}`
      if (!result.problems.some((p) => p.kind === kind)) result.problems.push({ kind, before: "", after: e.stack.split("\n").slice(1, 9).map((l) => l.trim().replace(/ \(.*page\.js/, " (")).join(" ") })
    }
  }
  for (const [i, { own, kind }] of plan.entries()) {
    if (spec.skip?.includes(i)) continue
    const said: string[] = []
    clock += own.pick([50, 1000, 5000])
    const view = harness.editor.prosemirrorView!
    try {
      if (overlay()) yield [{ key: "Escape" }]
      yield* ACTIONS[kind]({ editor: harness.editor, view, r: own, say: (what) => said.push(what) })
      result.actions.push(kind)
      result.said.push(said)
    } catch (e) {
      if (e instanceof Missed) {
        result.missed.push(`${kind}: ${e.message}`)
        if (!said.length) continue
        said.push(`(${e.message})`)
      } else if (e instanceof Swallowed) result.problems.push({ kind: "swallowed", before: said.at(-1) ?? "", after: e.message })
      else result.problems.push({ kind: `simulator: ${(e as Error).message.slice(0, 80)}`, before: said.at(-1) ?? "", after: String((e as Error).stack).slice(0, 400) })
      result.actions.push(kind)
      result.said.push(said)
    }
    if (spec.every && i < count - 1) {
      yield* finish()
      if (result.problems.length || result.refused) return result
    }
  }
  yield* finish()
  return result
}

type Reply = { input: Input[] } | { results: Result[]; reload?: string }

// Lets the page act on the input it has taken: ProseMirror reads a moved caret a task later
const ticks = new MessageChannel()
const waiting: (() => void)[] = []
ticks.port1.onmessage = () => waiting.shift()?.()
const tick = () =>
  new Promise<void>((resolve) => {
    waiting.push(resolve)
    ticks.port2.postMessage(0)
  })

const sim = {
  ready: false,
  /** Runs specs one after another; the driver calls next() until it gets results */
  begin(specs: Spec[], settings: Settings) {
    run = sessions(specs, settings)
    return sim.next()
  },
  async next(): Promise<Reply> {
    await tick()
    await tick()
    const { value } = await run!.next()
    return value as Reply
  },
  /** Opens a body by hand, to try one thing in it: evaluate(`sim.open("a **b**")`) */
  open: async (md: string) => harness.open(await api.load(md, "rule")),
  text: () => harness.editor.prosemirrorState.doc.textContent,
  blocks: () => harness.current(),
  selection: () => harness.editor.prosemirrorState.selection.toJSON(),
  /** What is finished so far, for a driver that lost the page */
  results: () => finished,
}

let run: AsyncGenerator<Reply, Reply, void> | undefined
let finished: Result[] = []

async function* sessions(specs: Spec[], settings: Settings): AsyncGenerator<Reply, Reply, void> {
  const results: Result[] = []
  finished = results
  for (const spec of specs) {
    // What the last session left open must not change this one
    if (overlay()) harness.open([])
    for (let i = 0; overlay() && i < 4; i++) {
      yield { input: i % 2 ? [{ click: [4, 4] }] : [{ key: "Escape" }] }
      await new Promise((r) => setTimeout(r, 20))
    }
    if (document.activeElement !== harness.editor.prosemirrorView!.dom) (document.activeElement as HTMLElement | null)?.blur()
    if (overlay()) return { results, reload: overlay()!.outerHTML.slice(0, 300) }
    const steps = session(spec, settings)
    for (;;) {
      const step = await steps.next()
      if (step.done) {
        results.push(step.value)
        break
      }
      yield { input: step.value }
    }
  }
  return { results }
}

declare global {
  interface Window {
    sim: typeof sim
  }
}
window.sim = sim
// Menus that fade only cost time
const still = document.head.appendChild(document.createElement("style"))
still.textContent = "*, *::before, *::after { animation: none !important; transition: none !important; scroll-behavior: auto !important }"
await mountFor(1)
names = await (await fetch("/docs")).json()
sim.ready = true
