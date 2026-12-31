/** A section's or a plan's state: what it is called, what it means, and its cell (WL-REQ-1335). In the order the section bar draws them. */
export const SECTION_STATES = [
  { state: "built", label: "Built", help: "all tasks of a plan for it have landed", fill: "border-(--color-accent-success) bg-(--color-accent-success)" },
  { state: "in_progress", label: "In progress", help: "work on a plan for it is under way", fill: "border-primary bg-primary dark:border-highlight dark:bg-highlight" },
  {
    state: "not_started",
    label: "Accepted, not started",
    help: "a plan for it is accepted, and no task has started",
    fill: "border-primary bg-highlight/30 dark:border-highlight",
  },
  {
    state: "no_record",
    label: "Accepted, no execution record",
    help: "a plan for it is accepted, but has no tasks that would show the work",
    fill: "border-divider-line/70 bg-[repeating-linear-gradient(135deg,color-mix(in_srgb,var(--color-divider-line)_50%,transparent)_0_2px,transparent_2px_4px)]",
  },
  { state: "draft", label: "Plan awaiting acceptance", help: "the plans for it are still drafts", fill: "border-dashed border-primary dark:border-highlight" },
  {
    state: "unplanned",
    label: "Unplanned",
    help: "no plan covers it",
    fill: "border-[color-mix(in_srgb,var(--color-accent)_75%,var(--color-text-primary))] bg-(--color-accent)/30",
  },
] as const

const byState = new Map<string, (typeof SECTION_STATES)[number]>(SECTION_STATES.map((entry) => [entry.state, entry]))

/** An unknown state shows its own word and a plain cell, never nothing */
export function sectionState(state = "") {
  return byState.get(state) ?? { state, label: state.replaceAll("_", " "), help: "", fill: "border-divider-line/70" }
}

/** A task's cell, by how far it is */
export const TASK_FILL: Record<string, string> = {
  landed: sectionState("built").fill,
  active: sectionState("in_progress").fill,
  unstarted: sectionState("not_started").fill,
}

const red = "text-[color-mix(in_srgb,var(--color-accent-warn)_70%,var(--color-text-primary))]"
const amber = "text-[color-mix(in_srgb,var(--color-accent)_60%,var(--color-text-primary))]"

/** Why a spec's open tasks wait, in the colours of WL-REQ-1962 */
export const STALL_TONE: Record<string, string> = {
  your_turn: "text-primary dark:text-highlight",
  failing: red,
  idle: red,
  blocked: "text-text-primary/75",
  machine: amber,
  working: amber,
}

/** "§3.1" for the anchor `sec-3.1` */
export const sectionNumber = (anchor = "") => `§${anchor.replace(/^sec-/, "")}`

/** The id of a plan's line under a spec, which `#p-WL-SPEC-3-WL-PLAN-9` links to */
export const planLineId = (spec: string, plan: string) => `p-${spec}-${plan}`
