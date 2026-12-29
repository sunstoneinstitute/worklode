import { atom, update } from 'claude-code'
import type { EngineInterface } from 'claude-code'

import type { Brief, Focus, PlanDoc, ProgressSpec, ProjectProgress, RuleShow, Session } from '../types'
import { failureLine, statusText } from './model'
import { json, run } from './session'

// The pane's focus (WL-REQ-1934): the specs the session works on, and the
// project's other stalled specs.

export const focus = atom({ plugin: 'lode-pane', key: 'focus' } as const, { specs: [], progress: [], others: [] } as Focus)

/** What the lode reads printed, as focusSpecs takes it. */
export type FocusInput = {
  brief: Brief | null
  plan: PlanDoc | null // `lode doc show <plan_doc> --json`
  rules: RuleShow[] // `lode show <rule> --json` per governing rule, without a plan
  pins: string[]
  progress: ProjectProgress | null // `lode doc progress --json`
  actor: string
}

const unique = (refs: string[]): string[] => [...new Set(refs)]

const allSpecs = (p: ProjectProgress | null): ProgressSpec[] =>
  (p?.groups ?? []).flatMap(g => g.specs ?? [])

// The governing rules whose specs a task without a plan focuses on.
// Invariants govern every task, so their specs say nothing about this one.
const governing = (brief: Brief): string[] =>
  brief.governed_by.filter(r => r.source !== 'invariant').map(r => r.rule)

// ponytail: reads the spec each covers edge names; a covered rule arranged in
// a second spec is missed until edges carry every arrangement.
const taskSpecs = (i: FocusInput): string[] => {
  if (!i.brief) return []
  if (i.brief.task.plan_doc) {
    return (i.plan?.edges ?? [])
      .filter(e => e.type === 'covers' && e.to_kind === 'spec')
      .map(e => `${e.to_key}-SPEC-${e.to_number}`)
  }
  const mine = governing(i.brief)

  return i.rules.filter(r => mine.includes(r.ref)).flatMap(r => (r.arranged_in ?? []).map(a => a.doc_ref))
}

// A spec is in flight for the actor when the actor holds a lease on one of
// its tasks, an approval or a decision on one awaits the actor, or the actor
// owns a draft plan of it. The read computes turn for its reader, the
// session's actor (WL-REQ-1963).
const inFlight = (i: FocusInput): string[] =>
  allSpecs(i.progress)
    .filter(s =>
      (s.plans ?? []).some(
        p =>
          (p.status === 'draft' && p.owner === i.actor) ||
          (p.tasks ?? []).some(t => (i.actor !== '' && t.lease_holder === i.actor) || Boolean(t.turn)),
      ),
    )
    .map(s => s.ref)

/** The focus in WL-REQ-1934's order; an empty step falls to the next. */
export const focusSpecs = (i: FocusInput): string[] => {
  for (const specs of [taskSpecs(i), i.pins, inFlight(i)]) if (specs.length) return unique(specs)

  return []
}

const ORDER = ['your_turn', 'failing', 'idle']

// The first of ORDER a spec has open tasks for, or -1.
const rank = (s: ProgressSpec): number =>
  ORDER.findIndex(reason => (s.counts ?? []).some(c => c.state === reason && c.count > 0))

/** The project's specs outside the focus with a your_turn, failing or idle task, in that order. */
export const otherSpecs = (progress: ProjectProgress | null, focus: string[]): ProgressSpec[] =>
  allSpecs(progress)
    .filter(s => !focus.includes(s.ref) && rank(s) >= 0)
    .sort((a, b) => rank(a) - rank(b))

// Pins live in the mod's own store, `pins[<project>]`, and are the only
// writes the pane makes (WL-RULE-1941).
type Pins = Record<string, string[]>

async function allPins($: EngineInterface): Promise<Pins> {
  return ((await $.store.get('pins')) as Pins | undefined) ?? {}
}

export async function readPins($: EngineInterface, project: string): Promise<string[]> {
  return (await allPins($))[project] ?? []
}

async function setPins($: EngineInterface, project: string, pins: (old: string[]) => string[]): Promise<void> {
  const all = await allPins($)
  await $.store.set('pins', { ...all, [project]: pins(all[project] ?? []) })
}

export async function pin($: EngineInterface, project: string, spec: string): Promise<void> {
  await setPins($, project, old => unique([...old, spec]))
}

export async function unpin($: EngineInterface, project: string, spec: string): Promise<void> {
  await setPins($, project, old => old.filter(p => p !== spec))
}

async function readJSON($: EngineInterface, cwd: string, argv: string[]) {
  return json(await run($, cwd, argv))
}

// Numbered like readSession, so a slow read for an older directory never
// overwrites a newer one.
let latest = 0

/**
 * Reads what the focus needs for the session, and stores the focus, each
 * focus spec's read and the other specs. Resolves to the pane line of a
 * failed project read (WL-REQ-1942), so a server that cannot be reached shows
 * its line with no task bound.
 */
export async function readFocus($: EngineInterface, s: Session): Promise<string | undefined> {
  const mine = ++latest
  const planDoc = s.brief?.task.plan_doc
  const ruleRefs = s.brief && !planDoc ? governing(s.brief) : []
  const [plan, rules, pins, progressRan] = await Promise.all([
    planDoc ? readJSON($, s.cwd, ['lode', 'doc', 'show', String(planDoc), '--json']) : null,
    Promise.all(ruleRefs.map(r => readJSON($, s.cwd, ['lode', 'show', r, '--json']))),
    readPins($, s.status?.project ?? ''),
    run($, s.cwd, ['lode', 'doc', 'progress', '--json']),
  ])
  const progress = json(progressRan)
  const specs = focusSpecs({
    brief: s.brief,
    plan,
    rules: rules.filter(Boolean),
    pins,
    progress,
    actor: s.status?.actor ?? '',
  })
  const reads = await Promise.all(specs.map(r => readJSON($, s.cwd, ['lode', 'doc', 'progress', r, '--json'])))
  if (mine !== latest) return undefined
  const read = reads.filter(Boolean)
  await update($, focus, () => ({ specs, progress: read, others: otherSpecs(progress, specs) }))
  $.ui.status(statusText(read))

  return failureLine(progressRan, '')
}
