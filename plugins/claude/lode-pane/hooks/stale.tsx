import type { EngineInterface, RenderInput } from 'claude-code'

import type { Brief, Session } from '../types'
import { chooseView } from './model'

// The stale worktree view (WL-REQ-1937). Clean up only fills the prompt; the
// person sends it (WL-RULE-1941).

/** Why the worktree is stale: the task is closed, else its branch is gone. */
export const staleReason = (brief: Brief | null): string =>
  chooseView('-', brief, true) === 'stale' ? 'The task is finished.' : "The task's branch is gone."

/** The request Clean up puts in the prompt box. */
export const cleanUpPrompt = (taskId: string, cwd: string): string =>
  `Worklode task ${taskId} is stale, so the worktree at ${cwd} is no longer needed. ` +
  'Check it for uncommitted or unpushed work. If there is any, stop and tell me what it is. ' +
  'Otherwise remove the worktree and switch this session to the main checkout.'

export function staleView($: EngineInterface, e: RenderInput<'Pane'>, s: Session) {
  const { Box, Button, Text } = $.ui.resolve(e)

  return (
    <Box flexDirection="column">
      <Box flexDirection="row" gap={2}>
        <Text>{s.taskId}</Text>
        <Text bold wrap="truncate-end">{s.brief?.task.title ?? ''}</Text>
      </Box>
      <Text dimColor>{s.brief?.task.state ?? 'unknown'} · this worktree is stale</Text>
      <Box marginTop={1}>
        <Text>{staleReason(s.brief)} Clean up this worktree and switch the session to main?</Text>
      </Box>
      <Box marginTop={1}>
        <Button key="clean-up" onPress={() => $.prompt.fill({ text: cleanUpPrompt(s.taskId, s.cwd) })}>
          Clean up
        </Button>
      </Box>
    </Box>
  )
}
