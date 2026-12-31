import { expect, mock, test } from 'claude-code/testing'

import { linkRefs } from './links'

const KEYS = ['WL', 'DP', 'AB']
const URL = 'https://lode.example'

const linked: [string, string][] = [
  ['see WL-12.', `see [WL-12](${URL}/WL-12).`],
  ['DP-3 and WL-4', `[DP-3](${URL}/DP-3) and [WL-4](${URL}/WL-4)`],
  ['WL-SPEC-80', `[WL-SPEC-80](${URL}/WL-SPEC-80)`],
  ['WL-PLAN-176', `[WL-PLAN-176](${URL}/WL-PLAN-176)`],
  ['WL-REQ-1943', `[WL-REQ-1943](${URL}/WL-REQ-1943)`],
  ['WL-RULE-1306', `[WL-RULE-1306](${URL}/WL-RULE-1306)`],
  ['WL-US-7', `[WL-US-7](${URL}/WL-US-7)`],
  [`AB-SPEC-8#sec-5`, `[AB-SPEC-8#sec-5](${URL}/AB-SPEC-8#sec-5)`],
  [`AB-SPEC-8#sec-5.7`, `[AB-SPEC-8#sec-5.7](${URL}/AB-SPEC-8#sec-5.7)`],
  ['(WL-12)', `([WL-12](${URL}/WL-12))`],
]

const unchanged = [
  'UTF-8 and SHA-256',
  'ZZ-12 has an unknown key',
  'wl-12 is not a ref',
  'branch WL-12-fix-the-thing',
  'see `WL-12` and ``a ` WL-13``',
  '[the task](https://lode.example/WL-12)',
  '[WL-12](https://lode.example/WL-12)',
  '<https://lode.example/WL-12>',
  'https://lode.example/WL-12',
  '```\nWL-12\n```',
  '~~~~ sh\nWL-12\n```\nWL-13\n~~~~',
]

test('refs of known projects are linked', () => {
  for (const [text, want] of linked) {
    expect(linkRefs(text, KEYS, URL)).toBe(want)
  }
})

test('non-refs, code, fences and links are left alone', () => {
  for (const text of unchanged) {
    expect(linkRefs(text, KEYS, URL)).toBe(text)
  }
})

test('text after a closed fence is linked', () => {
  expect(linkRefs('```\nWL-1\n```\nWL-2', KEYS, URL)).toBe(
    `\`\`\`\nWL-1\n\`\`\`\n[WL-2](${URL}/WL-2)`,
  )
})

test('a trailing slash on the server URL is dropped', () => {
  expect(linkRefs('WL-1', KEYS, `${URL}/`)).toBe(`[WL-1](${URL}/WL-1)`)
})

test('an empty server URL or no keys changes nothing', () => {
  expect(linkRefs('WL-12', KEYS, '')).toBe('WL-12')
  expect(linkRefs('WL-12', [], URL)).toBe('WL-12')
})

test('a reply is drawn with its refs linked', async ($, on) => {
  on('command.register', () => ({ value: { command: 'lode-pane' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  const clock = mock.clock(on)
  on('process.run', (_, e) => ({
    value: {
      exitCode: 0,
      stderr: '',
      isStdoutTruncated: false,
      isStderrTruncated: false,
      stdout: JSON.stringify(
        e.argv[1] === 'project'
          ? { projects: [{ key: 'WL' }] }
          : { server_url: URL },
      ),
    },
  }))
  // This hook stands for the engine, drawing the text it is passed.
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)

    return <Text>{(e.props as { text: string }).text}</Text>
  })

  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  // Lets the read started after session start land.
  await clock.settle()

  const ui = await $.ui.mount({
    plugin: 'lode-pane',
    surface: 'terminal',
    component: 'AssistantMessage',
    requestId: 'msg-1',
    props: { text: 'Done with WL-12.', isFirstOfReply: true },
  })
  expect((await ui.find({ type: 'Text' }))?.text).toBe(
    `Done with [WL-12](${URL}/WL-12).`,
  )
  await ui.unmount()
})
