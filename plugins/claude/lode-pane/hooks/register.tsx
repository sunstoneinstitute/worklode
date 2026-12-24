import { atom, read, update } from 'claude-code'
import type { EngineInterface, Register } from 'claude-code'

import type { GovernedRule } from '../types'

import { changeView } from './change'
import { readFocus } from './focus'
import { linkRefs } from './links'
import { blockedBy, chooseView, headerLine, refURL, ruleChanges, versionLabel } from './model'
import { readDiff, readRule, readSession } from './session'
import { staleView } from './stale'

// The task pane (WL-RULE-1932). It only reads (WL-RULE-1941).
export const PANE = 'lode-pane'
const TITLE = 'Worklode'

const links = atom({ plugin: 'lode-pane', key: 'links' } as const, {
  keys: [],
  serverURL: '',
})

// The rule rows opened in the task view, with their text (WL-REQ-1935).
const shown = atom({ plugin: 'lode-pane', key: 'shown' } as const, {} as Record<string, string>)

// The opened rule change (WL-REQ-1936); an empty rule draws the task view.
const change = atom({ plugin: 'lode-pane', key: 'change' } as const, { rule: '', diff: '' })

// Opens a rule change. A withdrawn rule has no diff to read.
async function openChange($: EngineInterface, cwd: string, r: GovernedRule): Promise<void> {
  const diff = r.status === 'withdrawn' ? '' : await readDiff($, cwd, r.rule, r.rule_version, r.current)
  await update($, change, () => ({ rule: r.rule, diff }))
}

// A second selection hides the rule's text.
async function toggleRule($: EngineInterface, cwd: string, rule: string): Promise<void> {
  if (rule in (await read($, shown))) {
    await update($, shown, ({ [rule]: _, ...rest }) => rest)

    return
  }
  const text = await readRule($, cwd, rule)
  await update($, shown, all => ({ ...all, [rule]: text }))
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

  // The task view of WL-REQ-1935, its rule changes last (WL-REQ-1936).
  on('ui.render', { component: 'Pane', requestId: PANE }, async ($, e) => {
    const { Box, Button, Link, Text } = $.ui.resolve(e)
    // The session atom lives in session.ts; the scan reads a literal ref here.
    const s = await read($, { plugin: 'lode-pane', key: 'session' } as const)
    if (s && chooseView(s.taskId, s.brief, s.branchExists) === 'stale') return staleView($, e, s)
    const brief = s?.brief
    if (!s || !brief || chooseView(s.taskId, brief, s.branchExists) !== 'task') {
      return <Text dimColor>No Worklode views yet.</Text>
    }
    const open = await read($, shown)
    const base = s.status?.server_url ?? ''
    const ref = (r: string) => {
      const href = refURL(base, r)

      return href ? <Link href={href}>{r}</Link> : <Text>{r}</Text>
    }
    const blockers = blockedBy(brief)
    const changes = ruleChanges(brief)
    const opened = await read($, change)
    const r = changes.find(c => c.rule === opened.rule)
    if (r) {
      return changeView($, e, brief.task.id, r, opened.diff, () => update($, change, () => ({ rule: '', diff: '' })))
    }

    return (
      <Box flexDirection="column">
        <Box flexDirection="row" gap={2}>
          {ref(brief.task.id)}
          <Text bold wrap="truncate-end">{brief.task.title}</Text>
        </Box>
        <Text dimColor>{headerLine(brief)}</Text>
        {blockers.length > 0 && (
          <Box flexDirection="column" marginTop={1}>
            <Text bold>Blocked by</Text>
            {blockers.map(b => (
              <Box flexDirection="row" gap={2} paddingLeft={2}>
                {ref(b.ref)}
                <Text wrap="truncate-end">{b.title}</Text>
              </Box>
            ))}
          </Box>
        )}
        {brief.governed_by.length > 0 && (
          <Box flexDirection="column" marginTop={1}>
            <Text bold>Governing rules</Text>
            {brief.governed_by.map(r => (
              <Box flexDirection="column" paddingLeft={2}>
                <Box flexDirection="row" gap={2}>
                  {ref(r.rule)}
                  <Button key={r.rule} plain onPress={() => toggleRule($, s.cwd, r.rule)}>
                    {r.heading} <Text dimColor>{versionLabel(r)}</Text>
                  </Button>
                </Box>
                {r.rule in open && <Text>{open[r.rule]}</Text>}
              </Box>
            ))}
          </Box>
        )}
        {changes.length > 0 && (
          <Box flexDirection="column" marginTop={1}>
            <Text bold>Rule changes ({changes.length})</Text>
            {changes.map(r => (
              <Button key={`change-${r.rule}`} plain onPress={() => openChange($, s.cwd, r)}>
                ▸ {r.rule}  {r.status === 'withdrawn' ? 'withdrawn' : versionLabel(r)}
              </Button>
            ))}
          </Box>
        )}
      </Box>
    )
  })
}
