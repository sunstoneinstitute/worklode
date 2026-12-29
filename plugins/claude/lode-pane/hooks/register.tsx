import { atom, read, update } from 'claude-code'
import type { EngineInterface, Register, RenderInput } from 'claude-code'

import type { Entity, GovernedRule, Session } from '../types'

import { menuFor } from './actions'
import type { Action } from './actions'
import { changeView } from './change'
import { featureView, fitRow, layout, rowView, taskLine, WIDTH } from './featureview'
import type { Ref, Row } from './featureview'
import { pin, readFocus, readPins, unpin } from './focus'
import { follow, unfollow } from './follow'
import { linkRefs } from './links'
import { chooseView, refURL, ruleChanges, versionLabel } from './model'
import { markFailed, readDiff, readSession } from './session'
import { staleView } from './stale'

// The task pane (WL-RULE-1932). It only reads (WL-RULE-1941).
export const PANE = 'lode-pane'
const TITLE = 'Worklode'

const links = atom({ plugin: 'lode-pane', key: 'links' } as const, {
  keys: [],
  serverURL: '',
})

// The opened rule change (WL-REQ-1936); an empty rule draws the feature view.
const change = atom({ plugin: 'lode-pane', key: 'change' } as const, { rule: '', diff: '' })

// The open actions menu (WL-REQ-1964); a null entity is closed.
const menu = atom({ plugin: 'lode-pane', key: 'menu' } as const, { entity: null, reason: '' })
const closeMenu = ($: EngineInterface) => update($, menu, () => ({ entity: null, reason: '' }))

// Opens a ref's menu. A spec reads its pin from the store, so the menu offers Pin or Unpin.
async function choose($: EngineInterface, s: Session | undefined, r: Ref): Promise<void> {
  const entity: Entity =
    r.entity.kind === 'spec'
      ? { ...r.entity, pinned: (await readPins($, s?.status?.project ?? '')).includes(r.entity.ref) }
      : r.entity
  await update($, menu, () => ({ entity, reason: r.reason }))
}

// Runs a menu choice. Only Pin writes, and to the mod's own store (WL-RULE-1941).
async function act($: EngineInterface, s: Session | undefined, x: Entity, a: Action, rules: GovernedRule[]): Promise<void> {
  await closeMenu($)
  if (a.do === 'fill') {
    await $.prompt.fill({ text: a.text })
  } else if (a.do === 'pin' || a.do === 'unpin') {
    const project = s?.status?.project ?? ''
    if (a.do === 'pin') await pin($, project, x.ref)
    else await unpin($, project, x.ref)
    if (s) await readFocus($, s)
  } else if (a.do === 'select') {
    await $.ui.focus({ requestId: PANE, key: `ref-${a.ref}` })
  } else if (a.do === 'show') {
    const r = rules.find(r => r.rule === x.ref)
    if (r && s) await openChange($, s.cwd, r)
  }
}

// The menu of WL-REQ-1964: the recommended action first and marked, Open a
// link to the action's own href or the ref's cockpit page.
function menuView(
  $: EngineInterface,
  e: RenderInput<'Pane'>,
  x: Entity,
  reason: string,
  href: string,
  run: (a: Action) => Promise<void>,
) {
  const { Box, Button, Link, Text } = $.ui.resolve(e)

  return (
    <Box flexDirection="column">
      <Text bold>{x.ref}</Text>
      {menuFor(x, reason).map((a, i) =>
        a.do === 'open' ? (
          <Text>
            {'  '}
            {(a.href ?? href) ? <Link href={a.href ?? href}>{a.label}</Link> : a.label}
          </Text>
        ) : (
          <Button key={`act-${a.key}`} plain autoFocus={i === 0 || undefined} onPress={() => run(a)}>
            {`${a.recommended ? '● ' : '  '}${a.label}`}
          </Button>
        ),
      )}
      <Button key="back" plain onPress={() => closeMenu($)}>
        Back
      </Button>
    </Box>
  )
}

// Opens a rule change. A withdrawn rule has no diff to read.
async function openChange($: EngineInterface, cwd: string, r: GovernedRule): Promise<void> {
  const diff = r.status === 'withdrawn' ? '' : await readDiff($, cwd, r.rule, r.rule_version, r.current)
  await update($, change, () => ({ rule: r.rule, diff }))
}

// Reads the session's task and its focus, and opens the pane unasked when it
// has a view. The engine seats an unasked pane only where a side pane fits.
// The follow of WL-REQ-1939 tracks the task, and an event that touches the
// focus reads both again without opening the pane. A failed read, the
// session's or the project's, leaves the status line entry empty and is read
// again on the follow's schedule (WL-REQ-1942).
async function refresh($: EngineInterface, cwd: string, open = true): Promise<void> {
  let s = await readSession($, cwd)
  if (!s) return
  if (!s.failure) {
    if (open && chooseView(s.taskId, s.brief, s.branchExists) === 'task') {
      await $.ui.open({ id: PANE, title: TITLE })
    }
    const failure = await readFocus($, s)
    if (failure) {
      s = { ...s, failure }
      await markFailed($, cwd, failure)
    }
  }
  follow($, s, watched($), () => refresh($, cwd, false))
  if (s.failure) $.ui.status(undefined)
}

// The scan reads literal refs, as the pane's render does.
const watched = ($: EngineInterface) => async () => ({
  progress: (await read($, { plugin: 'lode-pane', key: 'focus' } as const))?.progress ?? [],
  brief: (await read($, { plugin: 'lode-pane', key: 'session' } as const))?.brief ?? null,
})

// parse reads a `lode ... --json` run, or undefined when it failed.
function parse(ran: { exitCode: number; stdout: string }): any {
  if (ran.exitCode !== 0) {
    return undefined
  }
  try {
    return JSON.parse(ran.stdout)
  } catch {
    return undefined
  }
}

export const register: Register = on => {
  on('session.start', async ($, e, next) => {
    await $.command.register({
      name: PANE,
      description: 'Open or close the Worklode task pane',
    })
    // Read once the session has started, so it never waits on lode.
    $.clock.after(0, async () => {
      const [projects, status] = await Promise.all([
        $.process.run(['lode', 'project', 'list', '--json']).then(parse),
        $.process.run(['lode', 'status', '--json']).then(parse),
      ])
      await update($, links, () => ({
        keys: (projects?.projects ?? []).map((p: { key: string }) => p.key),
        serverURL: status?.server_url ?? '',
      }))
    })
    $.clock.after(0, () => refresh($, e.cwd))

    return next(e)
  })

  on('session.end', async ($, e, next) => {
    unfollow()

    return next(e)
  })

  // A subagent's directory is its own, not the session's.
  on('classic.CwdChanged', async ($, e, next) => {
    if (!e.agent_id) $.clock.after(0, () => refresh($, e.new_cwd))

    return next(e)
  })

  // Draws refs as links; the stored message keeps the plain text (WL-REQ-1943).
  on('ui.render', { component: 'AssistantMessage' }, async ($, e, next) => {
    const { keys, serverURL } = await read($, links)

    return next({
      ...e,
      props: { ...e.props, text: linkRefs(e.props.text, keys, serverURL) },
    })
  })

  // Run by the person, so an open is placed at any width.
  on('command.run', { command: PANE }, async $ => {
    const isUp = (await $.ui.panes()).some(
      pane => pane.id === PANE && pane.isPlaced,
    )
    if (isUp) {
      await $.ui.close({ id: PANE })

      return { text: 'Worklode pane closed.', isTextDisplayOnly: true }
    }
    await $.ui.open({ id: PANE, title: TITLE })

    return { text: 'Worklode pane opened.', isTextDisplayOnly: true }
  })

  // The feature view of WL-REQ-1935, its rule changes last (WL-REQ-1936).
  on('ui.render', { component: 'Pane', requestId: PANE }, async ($, e) => {
    const { Box, Text } = $.ui.resolve(e)
    // The session and focus atoms live in session.ts and focus.ts; the scan
    // reads literal refs here. A focus stored before its reads were added has none.
    const s = await read($, { plugin: 'lode-pane', key: 'session' } as const)
    if (s?.failure) return <Text>{s.failure}</Text>
    if (s && chooseView(s.taskId, s.brief, s.branchExists) === 'stale') return staleView($, e, s)
    const f = await read($, { plugin: 'lode-pane', key: 'focus' } as const)
    const progress = f?.progress ?? []
    const others = f?.others ?? []
    const brief = s && chooseView(s.taskId, s.brief, s.branchExists) === 'task' ? s.brief : null
    const changes = brief ? ruleChanges(brief) : []
    const opened = await read($, change)
    const r = changes.find(c => c.rule === opened.rule)
    if (brief && r) {
      return changeView($, e, brief.task.id, r, opened.diff, () => update($, change, () => ({ rule: '', diff: '' })))
    }
    const serverURL = s?.status?.server_url ?? ''
    const m = await read($, menu)
    if (m.entity) {
      const x = m.entity

      return menuView($, e, x, m.reason, refURL(serverURL, x.ref), a => act($, s, x, a, changes))
    }
    if (!brief && !progress.length && !others.length) {
      return <Text dimColor>No Worklode views yet.</Text>
    }
    const pick = (r: Ref) => choose($, s, r)
    const width = Math.min(WIDTH, e.props.bodyColumns)
    // The task line and the rule changes block take their rows first.
    const free = e.props.scroll.bodyRows - (brief ? 1 : 0) - (changes.length ? changes.length + 2 : 0)
    const changeRow = (r: GovernedRule): Row => [
      { text: '▸ ' },
      { text: r.rule, ref: { entity: { kind: 'rule', ref: r.rule }, reason: '' } },
      { text: `  ${r.status === 'withdrawn' ? 'withdrawn' : versionLabel(r)}` },
    ]

    return (
      <Box flexDirection="column">
        {brief && rowView($, e, fitRow(taskLine(brief, progress), width), serverURL, pick, 'task-line')}
        {featureView($, e, layout(progress, free, others, s?.status?.actor ?? '', brief?.task.id), width, serverURL, pick)}
        {changes.length > 0 && (
          <Box flexDirection="column" marginTop={1}>
            <Text bold>Rule changes ({changes.length})</Text>
            {changes.map(r => rowView($, e, changeRow(r), serverURL, pick))}
          </Box>
        )}
      </Box>
    )
  })
}
