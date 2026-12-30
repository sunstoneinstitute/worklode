import type { Decision } from "@/api/decisions"

/** The three answers to a yes-or-no question, as people say them */
export const YES_NO: Record<string, string> = { yes: "Yes", no: "No", unsure: "Not sure" }

/** How many options a question takes, in words: "Choose 2.", "Choose 1 to 3." */
export function picksHint(decision: Decision) {
  const count = decision.options?.length ?? 0
  const min = decision.min_picks ?? 1
  const max = decision.max_picks ?? count
  return min === max ? `Choose ${min}.` : `Choose ${min} to ${max}.`
}
