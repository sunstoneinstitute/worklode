import type { EngineInterface, HookStream, ProcessSpawnChunk, ProcessSpawnResult, Timer } from 'claude-code'

import type { Brief, ProgressSpec, Session } from '../types'
import { json, run } from './session'

// Live updates (WL-REQ-1939): the pane follows the project's events through
// the local event bus and reads its views again when an event touches them.
// Every lode run here is a read (WL-RULE-1941).

/** One `lode event tail --follow --json` line: an EventStreamFrame. */
export type Frame = {
  id: number
  attribution?: { kind?: string; id?: string; tasks?: { id: string }[] }
}

/** What an event is checked against: the focus specs' reads and the session's task. */
export type Watched = { progress: ProgressSpec[]; brief: Brief | null }

/**
 * Whether an event touches the focus: its attribution is a focus spec, one of
 * its plans or rules, or a task one of its plans minted; with a task, also the
 * task or a rule in its governed_by.
 */
export function needsRefresh(event: Frame, w: Watched): boolean {
  const a = event.attribution
  if (!a?.kind) return false
  const docs = w.progress.flatMap(s => [s.doc, ...(s.plans ?? []).map(p => p.doc)]).map(String)
  const rules = [
    ...w.progress.flatMap(s => (s.sections ?? []).map(x => x.rule ?? '')),
    ...(w.brief?.governed_by ?? []).map(g => g.rule),
  ]
  const tasks = [
    ...w.progress.flatMap(s => (s.plans ?? []).flatMap(p => (p.tasks ?? []).map(t => t.id))),
    ...(w.brief ? [w.brief.task.id] : []),
  ]
  const named = a.tasks?.length ? a.tasks.map(t => t.id) : a.kind === 'task' ? [a.id] : []
  if (a.kind === 'doc') return docs.includes(a.id ?? '')
  if (a.kind === 'rule') return rules.includes(a.id ?? '')

  return named.some(id => tasks.includes(id ?? ''))
}

// The last event id seen per project, `lastEvent[<project>]` in the mod's store,
// which outlives the session.
type Last = Record<string, number>

export async function readLast($: EngineInterface, project: string): Promise<number | undefined> {
  return ((await $.store.get('lastEvent')) as Last | undefined)?.[project]
}

async function setLast($: EngineInterface, project: string, id: number): Promise<void> {
  const all = ((await $.store.get('lastEvent')) as Last | undefined) ?? {}
  await $.store.set('lastEvent', { ...all, [project]: id })
}

// The one-shot tail's page size: a shorter page reached the newest event.
const PAGE = 200

// The newest event id. The one-shot tail lists oldest first, so this reads the
// narrowest recent window that holds events and pages to its end.
export async function readHead($: EngineInterface, cwd: string): Promise<number | undefined> {
  for (const since of ['1m', '1h', '24h']) {
    let page = json(await run($, cwd, ['lode', 'event', 'tail', '--since', since, '--json']))
    let head: number | undefined
    while (page?.events?.length) {
      head = page.next_after ?? page.events[page.events.length - 1].id
      if (page.events.length < PAGE) break
      page = json(await run($, cwd, ['lode', 'event', 'tail', '--after', String(head), '--json']))
    }
    if (head) return head
  }

  return undefined
}

const MIN_DELAY = 1000
const MAX_DELAY = 60_000
const UPTIME_RESET = 60_000
const DEBOUNCE = 1000

type Follow = { key: string; stop: () => void }

let current: Follow | undefined

/**
 * Keeps one follow running for the session's project and task, and starts a
 * new one when either changes. reread is the read an event that touches the
 * focus triggers; watched is what it is checked against. A session whose read
 * failed (WL-REQ-1942) gets no follow: reread runs on the restart schedule
 * until a read succeeds and starts the follow.
 */
export function follow($: EngineInterface, s: Session, watched: () => Promise<Watched>, reread: () => Promise<void>): void {
  const project = s.status?.project ?? ''
  const key = s.failure ? `retry ${s.cwd}` : `${project} ${s.taskId}`
  if (current?.key === key) return
  unfollow()
  if (s.failure) current = { key, stop: restart($, reread, true) }
  else if (project) current = { key, stop: start($, s.cwd, project, watched, reread) }
}

/** Stops the follow, as the session ends. */
export function unfollow(): void {
  current?.stop()
  current = undefined
}

/**
 * Runs attempt until stopped, after a wait when wait is set. The delay between
 * runs doubles from 1 s to 60 s and resets after a minute of uptime; an attempt
 * that throws is restarted like one that returned. halt runs on stop.
 */
function restart($: EngineInterface, attempt: () => Promise<void>, wait = false, halt = () => {}): () => void {
  let stopped = false
  let wake: (() => void) | undefined

  const sleep = (ms: number) =>
    new Promise<void>(resolve => {
      const t = $.clock.after(ms, () => resolve())
      wake = () => {
        t.cancel()
        resolve()
      }
    })

  // The loop ends when stopped or when the clock is gone with the module.
  void (async () => {
    let delay = MIN_DELAY
    for (let first = !wait; !stopped; first = false) {
      if (!first) {
        await sleep(delay)
        delay = Math.min(delay * 2, MAX_DELAY)
        if (stopped) return
      }
      const began = await $.clock.now()
      try {
        await attempt()
      } catch {}
      if ((await $.clock.now()) - began >= UPTIME_RESET) delay = MIN_DELAY
    }
  })().catch(() => {})

  return () => {
    stopped = true
    halt()
    wake?.()
  }
}

// The follow itself: one child at a time, restarted when it exits.
function start(
  $: EngineInterface,
  cwd: string,
  project: string,
  watched: () => Promise<Watched>,
  reread: () => Promise<void>,
): () => void {
  let stopped = false
  let child: HookStream<ProcessSpawnChunk, ProcessSpawnResult> | undefined
  let pending: Timer | undefined

  const onFrame = async (f: Frame) => {
    await setLast($, project, f.id)
    if (pending || !needsRefresh(f, await watched())) return
    pending = $.clock.after(DEBOUNCE, () => {
      pending = undefined
      if (!stopped) void reread()
    })
  }

  // Runs the child once and resolves the id its exit names, if any.
  const once = async (after: number): Promise<number | undefined> => {
    const argv = ['lode', 'event', 'tail', '--follow', '--project', project, '--json', '--after', String(after)]
    child = $.process.spawn({ argv, cwd })
    let out = ''
    let err = ''
    try {
      for await (const { stream, text } of child) {
        if (stream === 'stderr') {
          err += text
          continue
        }
        out += text
        const lines = out.split('\n')
        out = lines.pop() ?? ''
        for (const line of lines) {
          const f = parseFrame(line)
          if (f) await onFrame(f)
        }
      }
    } catch {
      // A child that cannot start is restarted like one that exited.
    }
    const m = /resume with --after (\d+)/.exec(err)

    return m ? Number(m[1]) : undefined
  }

  // A read that fails is restarted like a child that exited.
  return restart(
    $,
    async () => {
      let after = await readLast($, project)
      if (after === undefined) {
        after = await readHead($, cwd)
        if (after !== undefined) await setLast($, project, after)
      }
      if (after !== undefined && !stopped) {
        const resume = await once(after)
        if (resume !== undefined && !stopped) await setLast($, project, resume)
      }
    },
    false,
    () => {
      stopped = true
      pending?.cancel()
      void child?.return({ code: null, signal: null })
    },
  )
}

// A line that is not an event frame (no numeric id) is skipped.
function parseFrame(line: string): Frame | undefined {
  try {
    const f = JSON.parse(line)
    return typeof f?.id === 'number' ? f : undefined
  } catch {
    return undefined
  }
}
