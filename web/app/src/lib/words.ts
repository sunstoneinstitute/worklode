/** A note somebody typed as a bare keyword, as words: "needs-input" reads "Needs input". Anything else stays as typed. */
export function asWords(note: string) {
  if (!/^[a-z0-9]+([-_][a-z0-9]+)+$/.test(note)) return note
  const words = note.replaceAll(/[-_]/g, " ")
  return words[0].toUpperCase() + words.slice(1)
}
