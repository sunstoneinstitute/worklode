import { atom, update } from 'claude-code'
import type { EngineInterface } from 'claude-code'

import type { Session } from '../types'
import { taskIdFromDir } from './model'

// Finds the session's task and reads it (WL-REQ-1934). Only read commands
// run here (WL-RULE-1941).

export const session = atom({ plugin: 'lode-pane', key: 'session' } as const, {
  cwd: '',
  taskId: '',
  status: null,
  brief: null,
  branchExists: false,
} as Session)

export type Ran = { exitCode: number; stdout: string } | undefined

export function run($: EngineInterface, cwd: string, argv: string[]): Promise<Ran> {
  return $.process.run(argv, { cwd }).catch(() => undefined)
}

const ok = (ran: Ran): string => (ran?.exitCode === 0 ? ran.stdout.trim() : '')

export const json = (ran: Ran) => {
  try {
    return ok(ran) ? JSON.parse(ok(ran)) : null
  } catch {
    return null
  }
}

// Each read is numbered so a slow read for an older directory never
// overwrites a newer one.
let latest = 0

// Resolves to what it stored, or undefined when a newer read superseded it.
export async function readSession($: EngineInterface, cwd: string): Promise<Session | undefined> {
  const mine = ++latest
  const stamped = ok(await run($, cwd, ['git', 'config', '--worktree', '--get', 'worklode.task-id']))
  const taskId = stamped || taskIdFromDir(cwd)
  const [status, brief] = await Promise.all([
    run($, cwd, ['lode', 'status', '--json']).then(json),
    taskId ? run($, cwd, ['lode', 'task', 'brief', taskId, '--json']).then(json) : null,
  ])
  const branch: string = brief?.branch ?? ''
  const branchExists =
    branch !== '' && (await run($, cwd, ['git', 'rev-parse', '--verify', branch]))?.exitCode === 0
  if (mine !== latest) return undefined
  const read: Session = { cwd, taskId, status, brief, branchExists }
  await update($, session, () => read)

  return read
}

// A rule's text as the task view shows it beneath its row (WL-REQ-1935).
export async function readRule($: EngineInterface, cwd: string, rule: string): Promise<string> {
  return ok(await run($, cwd, ['lode', 'show', rule, '--inline'])) || `Could not read ${rule}.`
}

// A rule's change since the task's governed version (WL-REQ-1936).
export async function readDiff($: EngineInterface, cwd: string, rule: string, from: number, to: number): Promise<string> {
  const argv = ['lode', 'diff', rule, '--from', String(from), '--to', String(to)]

  return ok(await run($, cwd, argv)) || `Could not read the diff of ${rule}.`
}
