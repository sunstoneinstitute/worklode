import { atom, read, update } from 'claude-code'
import type { Register } from 'claude-code'

import { linkRefs } from './links'
import { readSession } from './session'

// The task pane (WL-RULE-1932). It only reads (WL-RULE-1941).
export const PANE = 'lode-pane'
const TITLE = 'Worklode'

const links = atom({ plugin: 'lode-pane', key: 'links' } as const, {
  keys: [],
  serverURL: '',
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
    $.clock.after(0, () => readSession($, e.cwd))

    return next(e)
  })

  // A subagent's directory is its own, not the session's.
  on('classic.CwdChanged', async ($, e, next) => {
    if (!e.agent_id) $.clock.after(0, () => readSession($, e.new_cwd))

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

  on('ui.render', { component: 'Pane', requestId: PANE }, async ($, e) => {
    const { Text } = $.ui.resolve(e)

    return <Text dimColor>No Worklode views yet.</Text>
  })
}
