// The coding agents a session may name (model.KnownAgents)
const NAMES: Record<string, string> = {
  "claude-code": "Claude Code",
  codex: "Codex",
  copilot: "Copilot",
  cursor: "Cursor",
  aider: "Aider",
  opencode: "OpenCode",
  amp: "Amp",
  pi: "Pi",
}

/** A coding agent as people call it. One this list does not know shows as it was reported. */
export function agentName(agent: string | undefined) {
  if (!agent) return "Agent"
  return NAMES[agent] ?? agent
}
