import type { Entity, ProgressPlan } from '../types'

// The actions menu (WL-REQ-1964): what a ref offers, by its entity and stall
// reason. Every action but Open, Pin, Show and Select fills the prompt; none
// writes to Worklode (WL-RULE-1941).

type Row = { key: string; label: string } & (
  | { do: 'fill'; text: string } // `$.prompt.fill`
  | { do: 'open'; href?: string } // href, else the ref's cockpit page
  | { do: 'pin' }
  | { do: 'unpin' }
  | { do: 'select'; ref: string } // moves the selection to that ref's row
  | { do: 'show' } // the rule's text in the pane
)

export type Action = Row & { recommended: boolean }

const short = (ref: string): string => ref.replace(/^[A-Z][A-Z0-9]*-/, '')

const open = (label = 'Open'): Row => ({ key: 'open', label, do: 'open' })

// "Open the PR" opens the PR's URL; without one, Open is the cockpit page.
const openPR = (href?: string): Row => (href ? { key: 'open', label: 'Open the PR', do: 'open', href } : open())

const fill = (key: string, label: string, text: string): Row => ({ key, label, do: 'fill', text })

const prName = (pr?: number): string => (pr ? `PR #${pr}` : 'the PR')

const loop = (plan: string, label: string): Row => fill('loop', label, `/lode:start-agent-loop ${plan}`)

// The catalogue's rows for one ref, the recommended one first when there is one.
// A your_turn task is a review or a decision by the read's turn; a read
// without one offers neither.
const rows = (x: Entity, reason: string): [Row | null, ...Row[]] => {
  switch (x.kind) {
    case 'task':
      if (reason === 'idle') {
        return x.plan
          ? [loop(x.plan, `Start a loop on ${short(x.plan)}`), fill('next', 'Work it here', `/lode:next ${x.ref}`)]
          : [null, fill('next', 'Work it here', `/lode:next ${x.ref}`)]
      }
      if (reason === 'your_turn' && x.turn === 'approval') {
        // Without a PR the approval is on the task: review it on its cockpit page.
        return x.prURL
          ? [fill('review', 'Review the PR', `Review ${prName(x.pr)} for ${x.ref}.`), openPR(x.prURL)]
          : [open('Review it')]
      }
      if (reason === 'your_turn' && x.turn === 'decision') {
        return [fill('decide', 'Answer the decision', `Show me the open decision on ${x.ref} and help me answer it.`), open()]
      }
      if (reason === 'failing') {
        return [
          fill('fix', 'Fix the checks', `Investigate the failing checks on ${prName(x.pr)} for ${x.ref} and fix them.`),
          openPR(x.prURL),
        ]
      }
      if (reason === 'blocked' && x.blocker) {
        return [{ key: 'blocker', label: 'Show the blocker', do: 'select', ref: x.blocker }, open()]
      }

      return [null, open()]
    case 'plan':
      if (reason === 'accept') return [fill('accept', 'Accept it', `Run \`lode doc accept ${x.ref}\`.`), open()]
      if (reason === 'idle') return [loop(x.ref, 'Start a loop'), open()]

      return [null, open()]
    case 'section':
      return [fill('plan', 'Plan it', `Write a plan covering ${x.rules.join(', ')}.`), open()]
    case 'spec':
      return [x.pinned ? { key: 'pin', label: 'Unpin it', do: 'unpin' } : { key: 'pin', label: 'Pin it', do: 'pin' }, open()]
    case 'rule':
      return [{ key: 'show', label: 'Show its text', do: 'show' }, open()]
  }
}

/** The menu of WL-REQ-1964 for a ref and its stall reason, recommended first. */
export const menuFor = (entity: Entity, reason: string): Action[] => {
  const [first, ...rest] = rows(entity, reason)

  return [...(first ? [{ ...first, recommended: true }] : []), ...rest.map(r => ({ ...r, recommended: false }))]
}

/** A plan's reason in the menu: `accept` for a draft the actor owns (WL-REQ-1962), `idle` with an idle task, else none. */
export const planReason = (p: ProgressPlan, actor: string): string => {
  if (p.status === 'draft' && actor !== '' && p.owner === actor) return 'accept'

  return (p.tasks ?? []).some(t => t.class !== 'landed' && t.stall === 'idle') ? 'idle' : ''
}
