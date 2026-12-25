import { expect, mock, test } from 'claude-code/testing'

import { failureLine } from './model'
import { PANE } from './register'

// The pane lines of WL-REQ-1942, from what lode printed as it failed.
const ran = (exitCode: number, stderr: string) => ({ exitCode, stdout: '', stderr })

const lines: [string, ReturnType<typeof ran>, string | undefined][] = [
  ['lode not on PATH', ran(-1, 'Executable not found in $PATH: "lode" (ENOENT)'), 'lode not found'],
  ['an authentication failure', ran(1, 'server error (401): unauthorized\n'), 'not signed in: run lode login'],
  [
    'a refused connection',
    ran(1, 'GET /api/v1/tasks/WL-1/brief: Get "http://127.0.0.1:1/api/v1/tasks/WL-1/brief": dial tcp 127.0.0.1:1: connect: connection refused\n'),
    'server unreachable, retrying',
  ],
  ['a gateway with the server down', ran(1, 'server error (503): service unavailable\n'), 'server unreachable, retrying'],
  ['a run that timed out', ran(-1, 'lode timed out after 30000 ms'), 'server unreachable, retrying'],
  ['an unknown task id', ran(1, 'server error (404): not found\n'), 'task WL-1 not found'],
  ['an unknown failure', ran(1, '/repo is not bound to a Worklode task\n'), undefined],
  ['a run that worked', ran(0, ''), undefined],
]

for (const [name, r, want] of lines) {
  test(`failureLine: ${name}`, () => {
    expect(failureLine(r, 'WL-1')).toBe(want)
  })
}

const CWD = '/repo/.worktrees/WL-1-t'
const BRIEF = {
  task: { id: 'WL-1', state: 'in_progress', title: 't' },
  branch: 'WL-1-t',
  open_blockers: [],
  blocking_plans: [],
  lease: null,
  governed_by: [],
}

const answer = (exitCode: number, stdout = '', stderr = '') => ({
  value: { exitCode, stdout, stderr, isStdoutTruncated: false, isStderrTruncated: false },
})

test('a lode that fails once and then answers clears the line on the next read', async ($, on) => {
  let statusRuns = 0
  const status: (string | undefined)[] = []
  on('command.register', () => ({ value: { command: PANE } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.open', () => ({ value: { isPlaced: true } }))
  on('ui.status', (_, e) => {
    status.push(e.text)

    return { value: undefined }
  })
  on('process.spawn', async function* () {
    return { value: { code: 1, signal: null } }
  })
  on('process.run', (_, e) => {
    const argv = e.argv.join(' ')
    if (argv.startsWith('git config')) return answer(0, 'WL-1\n')
    // The session read runs in the worktree; the links read at session start does not.
    if (argv === 'lode status --json' && e.init?.cwd === CWD) {
      return ++statusRuns === 1
        ? answer(1, '', 'dial tcp 127.0.0.1:8080: connect: connection refused\n')
        : answer(0, JSON.stringify({ worktree: CWD, project: 'worklode' }))
    }
    if (argv === 'lode status --json') return answer(0, JSON.stringify({ worktree: CWD, project: 'worklode' }))
    if (argv.startsWith('lode task brief')) return answer(0, JSON.stringify(BRIEF))
    if (argv.startsWith('git rev-parse')) return answer(0)
    if (argv === 'lode event tail --since 1m --json') return answer(0, JSON.stringify({ events: [{ id: 7 }], next_after: 7 }))

    return answer(1)
  })
  mock.store(on, {})
  const clock = mock.clock(on)
  const text = async () => {
    const ui = await $.ui.mount({
      plugin: 'lode-pane',
      surface: 'terminal',
      component: 'Pane',
      requestId: PANE,
      props: { title: 'Worklode', isFocused: false, bodyColumns: 60, placement: 'dock', scroll: { offset: 0, bodyRows: 20 }, view: {} },
    })
    const got = (await ui.find({ type: 'Text' }))?.text
    await ui.unmount()

    return got
  }

  await $.session.start({ cwd: CWD, surface: 'terminal', isInteractive: true })
  await clock.settle()
  expect(await text()).toBe('server unreachable, retrying')
  expect(status).toEqual([undefined])

  await clock.advance(999)
  expect(statusRuns).toBe(1)
  await clock.advance(1)
  expect(statusRuns).toBe(2)
  expect(await text()).toBe('WL-1 in_progress')
})
