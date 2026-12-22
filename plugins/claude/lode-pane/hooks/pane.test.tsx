import { expect, test } from 'claude-code/testing'

import { PANE } from './register'

test('/lode-pane opens the pane and a second run closes it', async ($, on) => {
  // These hooks stand for the engine's pane record.
  const open = new Set<string>()
  on('command.register', () => ({ value: { command: PANE } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.open', (_, e) => {
    open.add(e.id)

    return { value: { isPlaced: true } }
  })
  on('ui.close', (_, e) => {
    open.delete(e.id)

    return { value: undefined }
  })
  on('ui.panes', () => ({
    value: [...open].map(id => ({
      id,
      title: id,
      isShown: true,
      isFocused: false,
      isPlaced: true,
    })),
  }))

  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })

  // The person types it at the prompt, as an asked open needs.
  const typed = {
    command: PANE,
    args: '',
    origin: { kind: 'composer' },
    presentation: { isFullscreen: true, columns: 80 },
  } as const

  await $.command.run(typed)
  expect(open.has(PANE)).toBe(true)

  await $.command.run(typed)
  expect(open.has(PANE)).toBe(false)
})

test('the pane draws a placeholder line', async $ => {
  for (const surface of ['terminal', 'desktop'] as const) {
    const ui = await $.ui.mount({
      plugin: 'lode-pane',
      surface,
      component: 'Pane',
      requestId: PANE,
      props: {
        title: 'Worklode',
        isFocused: false,
        bodyColumns: 40,
        placement: 'dock',
        scroll: { offset: 0, bodyRows: 20 },
        view: {},
      },
    })
    expect((await ui.find({ type: 'Text' }))?.text).toBe('No Worklode views yet.')
    await ui.unmount()
  }
})
