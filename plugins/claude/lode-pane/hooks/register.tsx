import { atom, read, update } from 'claude-code'
import type { EngineInterface, Register } from 'claude-code'

import type { GovernedRule } from '../types'

import { changeView } from './change'
import { featureView, layout, taskLine, WIDTH } from './featureview'
import { readFocus } from './focus'
import { linkRefs } from './links'
import { chooseView, refURL, ruleChanges, versionLabel } from './model'
import { readDiff, readSession } from './session'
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

// Opens a rule change. A withdrawn rule has no diff to read.
async function openChange($: EngineInterface, cwd: string, r: GovernedRule): Promise<void> {
  const diff = r.status === 'withdrawn' ? '' : await readDiff($, cwd, r.rule, r.rule_version, r.current)
  await update($, change, () => ({ rule: r.rule, diff }))
}

// Reads the session's task and its focus, and opens the pane unasked when it
// has a view. The engine seats an unasked pane only where a side pane fits.
async function refresh($: EngineInterface, cwd: string): Promise<void> {
  const s = await readSession($, cwd)
  if (!s) return
  if (chooseView(s.taskId, s.brief, s.branchExists) === 'task') {
    await $.ui.open({ id: PANE, title: TITLE })
  }
  await readFocus($, s)
}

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
    const { Box, Button, Link, Text } = $.ui.resolve(e)
    // The session and focus atoms live in session.ts and focus.ts; the scan
    // reads literal refs here. A focus stored before its reads were added has none.
    const s = await read($, { plugin: 'lode-pane', key: 'session' } as const)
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
    if (!brief && !progress.length && !others.length) {
      return <Text dimColor>No Worklode views yet.</Text>
    }
    const href = brief ? refURL(s?.status?.server_url ?? '', brief.task.id) : ''
    // The task line and the rule changes block take their rows first.
    const free = e.props.scroll.bodyRows - (brief ? 1 : 0) - (changes.length ? changes.length + 2 : 0)

    return (
      <Box flexDirection="column">
        {brief && (
          <Box flexDirection="row" gap={1}>
            {href ? <Link href={href}>{brief.task.id}</Link> : <Text>{brief.task.id}</Text>}
            <Text wrap="truncate-end">{taskLine(brief, progress)}</Text>
          </Box>
        )}
        {featureView($, e, layout(progress, free, others), Math.min(WIDTH, e.props.bodyColumns))}
        {changes.length > 0 && (
          <Box flexDirection="column" marginTop={1}>
            <Text bold>Rule changes ({changes.length})</Text>
            {changes.map(r => (
              <Button key={`change-${r.rule}`} plain onPress={() => openChange($, s!.cwd, r)}>
                ▸ {r.rule}  {r.status === 'withdrawn' ? 'withdrawn' : versionLabel(r)}
              </Button>
            ))}
          </Box>
        )}
      </Box>
    )
  })
}
