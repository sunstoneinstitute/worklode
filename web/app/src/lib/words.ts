/** A note somebody typed as a bare keyword, as words: "needs-input" reads "Needs input". Anything else stays as typed. */
export function asWords(note: string) {
  if (!/^[a-z0-9]+([-_][a-z0-9]+)+$/.test(note)) return note
  const words = note.replaceAll(/[-_]/g, " ")
  return words[0].toUpperCase() + words.slice(1)
}

/** A rule's kind as text says it: "userstory" reads "user story", and any other kind is already a word (WL-REQ-1642) */
export function ruleKindWords(kind = "") {
  return kind === "userstory" ? "user story" : kind
}

/** The stage a dependency is for, as the types name it: `specDependsOn` is for the design */
const STAGES: Record<string, string> = { spec: "design", build: "build", deploy: "deployment" }

/** The kind of a dependency between tasks: "spec" reads "for design" */
export function stageWords(kind: string) {
  return `for ${STAGES[kind] ?? kind}`
}

/**
 * A link's type as a verb and what follows its object: `specDependsOn` is
 * ["depends on", "for design"], so a sentence can put the object between them.
 * Any other type is its own words: `conflictsWith` reads "conflicts with".
 */
export function linkWords(type = ""): [verb: string, tail: string] {
  const stage = /^(\w+)DependsOn$/.exec(type)?.[1]
  if (stage) return ["depends on", stageWords(stage)]
  return [type.replaceAll(/[A-Z]/g, (letter) => ` ${letter.toLowerCase()}`), ""]
}

/** A project's name where a page only mentions it: "flokk: rule-driven identity reconciliation" reads "flokk" */
export function shortProjectName(name = "") {
  return name.split(": ")[0].trim() || name
}
