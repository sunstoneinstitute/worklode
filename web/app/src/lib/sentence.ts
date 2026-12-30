/** A server's reason as a sentence of its own: it starts with a capital and ends with a full stop */
export function asSentence(reason: string) {
  const text = reason.trim()
  return text.charAt(0).toUpperCase() + text.slice(1) + (/[.!?]$/.test(text) ? "" : ".")
}
