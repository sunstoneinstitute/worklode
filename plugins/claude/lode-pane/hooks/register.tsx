import type { Register } from 'claude-code'

// The task pane (WL-RULE-1932). It only reads (WL-RULE-1941).
export const PANE = 'lode-pane'
const TITLE = 'Worklode'

export const register: Register = on => {
  on('session.start', async ($, e, next) => {
    await $.command.register({
      name: PANE,
      description: 'Open or close the Worklode task pane',
    })

    return next(e)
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
