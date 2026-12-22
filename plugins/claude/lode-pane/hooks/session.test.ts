import { expect, mock, test } from 'claude-code/testing'

import type { Session } from '../types'

const MAIN = '/repo'
const STAMPED = '/repo/.worktrees/renamed'
const NAMED = '/repo/.worktrees/WL-8-thing'

// The host the stubbed process.run answers for: stamps by directory, briefs
// by task id, and the branches that exist.
const STAMPS: Record<string, string> = { [STAMPED]: 'WL-7' }
const brief = (id: string, branch: string) => ({
  task: { id, state: 'in_progress', title: id },
  branch,
  open_blockers: [],
  lease: null,
  governed_by: [],
})
const BRIEFS: Record<string, object> = {
  'WL-7': brief('WL-7', 'WL-7-renamed'),
  'WL-8': brief('WL-8', 'WL-8-thing'),
}
const BRANCHES = ['WL-7-renamed']
const STATUS = { worktree: '', project: 'WL', server_url: 'https://lode.example', actor: 'a' }

const answer = (exitCode: number, stdout = '') => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

type On = Parameters<Extract<Parameters<typeof test>[1], (...a: never[]) => unknown>>[1]

// Stands for the engine: answers process.run and records what the pane stores.
function host(on: On) {
  const seen = { ran: [] as string[], session: undefined as unknown }
  on('state.set', (_, e, next) => {
    if (e.key === 'session') seen.session = e.value

    return next(e)
  })
  on('command.register', () => ({ value: { command: 'lode-pane' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('classic.CwdChanged', () => ({}))
  on('process.run', (_, e) => {
    const argv = e.argv.join(' ')
    const cwd = e.init?.cwd ?? ''
    const arg = e.argv[3] ?? ''
    seen.ran.push(argv)
    if (argv.startsWith('git config')) {
      return STAMPS[cwd] ? answer(0, `${STAMPS[cwd]}\n`) : answer(1)
    }
    if (argv === 'lode status --json') return answer(0, JSON.stringify(STATUS))
    if (argv.startsWith('lode task brief')) {
      const b = BRIEFS[arg]
      return b ? answer(0, JSON.stringify(b)) : answer(1)
    }
    if (argv.startsWith('git rev-parse')) return answer(BRANCHES.includes(arg) ? 0 : 128)

    return answer(127)
  })

  return seen
}

const want = (cwd: string, taskId: string, branchExists: boolean): Session => ({
  cwd,
  taskId,
  status: STATUS,
  brief: taskId ? (BRIEFS[taskId] as Session['brief']) : null,
  branchExists,
})

const cases: [string, string, Session][] = [
  ['a stamped worktree', STAMPED, want(STAMPED, 'WL-7', true)],
  ['a directory-name fallback', NAMED, want(NAMED, 'WL-8', false)],
  ['the main checkout', MAIN, want(MAIN, '', false)],
]

for (const [name, cwd, expected] of cases) {
  test(`session start reads ${name}`, async ($, on) => {
    const seen = host(on)
    const clock = mock.clock(on)

    await $.session.start({ cwd, surface: 'terminal', isInteractive: true })
    await clock.settle()

    expect(seen.session).toEqual(expected)
    if (!expected.taskId) expect(seen.ran.some(a => a.startsWith('lode task brief'))).toBe(false)
  })
}

test('a cwd change switches the task', async ($, on) => {
  const seen = host(on)
  const clock = mock.clock(on)

  await $.session.start({ cwd: STAMPED, surface: 'terminal', isInteractive: true })
  await clock.settle()
  await $.classic.CwdChanged({ old_cwd: STAMPED, new_cwd: NAMED })
  await clock.settle()

  expect(seen.session).toEqual(want(NAMED, 'WL-8', false))
})
