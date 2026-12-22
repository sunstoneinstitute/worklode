import type { EngineInterface, RenderInput } from 'claude-code'

import type { GovernedRule } from '../types'

// An opened rule change (WL-REQ-1936): its diff, or its withdrawal, with Apply
// and Back. Apply only fills the prompt; the person sends it (WL-RULE-1941).

/** What a withdrawn rule shows in place of a diff. */
export const withdrawal = (r: GovernedRule): string =>
  `${r.rule} was withdrawn.` + (r.resolves_to?.length ? ` It resolves to ${r.resolves_to.join(', ')}.` : '')

/** The request Apply puts in the prompt box. */
export const applyPrompt = (taskId: string, r: GovernedRule): string => {
  const was = `${r.rule} (${r.heading}) governs Worklode task ${taskId} at v${r.rule_version}`
  if (r.status === 'withdrawn') {
    const to = r.resolves_to?.length
      ? `to ${r.resolves_to.join(', ')}, the rules it resolves to`
      : 'off the withdrawn rule'

    return `${was}, and was withdrawn at v${r.current}. ` +
      `Update this task's work for the withdrawal, then move the task's governing link ${to}.`
  }

  return `${was}, and v${r.current} is now current. Read \`lode diff ${r.rule} --from ${r.rule_version} --to ${r.current}\`, ` +
    `apply v${r.current} to this task's work, then move the task's governing link to v${r.current}.`
}

export function changeView(
  $: EngineInterface,
  e: RenderInput<'Pane'>,
  taskId: string,
  r: GovernedRule,
  diff: string,
  back: () => Promise<unknown>,
) {
  const { Box, Button, Text } = $.ui.resolve(e)
  const gone = r.status === 'withdrawn'

  return (
    <Box flexDirection="column">
      <Box flexDirection="row" gap={2}>
        <Text>{r.rule}</Text>
        <Text bold wrap="truncate-end">{r.heading}</Text>
        <Text dimColor>{gone ? 'withdrawn' : `v${r.rule_version} → v${r.current}`}</Text>
      </Box>
      <Box marginTop={1}>
        <Text>{gone ? withdrawal(r) : diff}</Text>
      </Box>
      <Box flexDirection="row" gap={2} marginTop={1}>
        <Button key="apply" onPress={() => $.prompt.fill({ text: applyPrompt(taskId, r) })}>
          Apply
        </Button>
        <Button key="back" onPress={back}>
          Back
        </Button>
      </Box>
    </Box>
  )
}
