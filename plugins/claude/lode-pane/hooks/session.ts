import { atom, update } from 'claude-code'
import type { EngineInterface } from 'claude-code'

import type { Session } from '../types'
import { failureLine, taskIdFromDir } from './model'

// Finds the session's task and reads it (WL-REQ-1934). Only read commands
// run here (WL-RULE-1941).

export const session = atom({ plugin: 'lode-pane', key: 'session' } as const, {
  cwd: '',
  taskId: '',
  status: null,
  brief: null,
  branchExists: false,
} as Session)

export type Ran = { exitCode: number; stdout: string; stderr?: string } | undefined

// A run that cannot start or times out reads as exit -1, its reason as stderr.
export function run($: EngineInterface, cwd: string, argv: string[]): Promise<Ran> {
  return $.process.run(argv, { cwd }).catch((e: unknown) => ({
    exitCode: -1,
    stdout: '',
    stderr: e instanceof Error ? e.message : String(e),
  }))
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
  const [statusRan, briefRan] = await Promise.all([
    run($, cwd, ['lode', 'status', '--json']),
    taskId ? run($, cwd, ['lode', 'task', 'brief', taskId, '--json']) : undefined,
  ])
  const status = json(statusRan)
  const brief = json(briefRan)
  const failure = failureLine(statusRan, taskId) ?? failureLine(briefRan, taskId)
  const branch: string = brief?.branch ?? ''
  const branchExists =
    branch !== '' && (await run($, cwd, ['git', 'rev-parse', '--verify', branch]))?.exitCode === 0
  if (mine !== latest) return undefined
  const read: Session = { cwd, taskId, status, brief, branchExists, ...(failure ? { failure } : {}) }
  await update($, session, () => read)

  return read
}

// Records a failed read that came after the session's, such as the project read.
export async function markFailed($: EngineInterface, cwd: string, failure: string): Promise<void> {
  await update($, session, s => (s.cwd === cwd ? { ...s, failure } : s))
}

// A rule's change since the task's governed version (WL-REQ-1936).
export async function readDiff($: EngineInterface, cwd: string, rule: string, from: number, to: number): Promise<string> {
  const argv = ['lode', 'diff', rule, '--from', String(from), '--to', String(to)]

  return ok(await run($, cwd, argv)) || `Could not read the diff of ${rule}.`
}
