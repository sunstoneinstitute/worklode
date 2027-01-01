/** A server's reason as a sentence of its own: it starts with a capital and ends with a full stop, or with `end` */
export function asSentence(reason: string, end = ".") {
  const text = reason.trim()
  if (!text) return ""
  // An address or an id keeps its spelling: "ada@example.org is already invited"
  const start = /^[a-z]*[^a-z\s,;:.'’-]/.test(text) ? text[0] : text[0].toUpperCase()
  return start + text.slice(1) + (/[.!?:]”?$/.test(text) ? "" : end)
}

const LIST = new Intl.ListFormat("en-GB")
/** "ada", "ada and bob", "ada, bob and cy" */
export const listed = (words: string[]) => LIST.format(words)
