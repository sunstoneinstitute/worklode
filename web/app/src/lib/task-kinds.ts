/**
 * The kinds a task's address can name (ns.TaskKinds), and the kind-free
 * "task" that stands for any of them (WL-RULE-1306)
 */
export const TASK_PATHS = ["bug", "chore", "decision", "design", "feature", "rally", "review", "spike", "task"] as const
