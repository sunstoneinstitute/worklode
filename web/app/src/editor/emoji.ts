import EMOJI from "../../../../internal/ui/assets/emoji.json"

/** The emoji of each shortcode the server's Markdown parser reads (scripts/gen-emoji.py) */
export const emoji: Record<string, string | undefined> = Object.assign(Object.create(null), EMOJI)

/** The emoji whose shortcode has `query` in it, best match first */
export function findEmoji(query: string): string[] {
  const q = query.toLowerCase().trim().replace(/[\s-]+/g, "_")
  const names = Object.keys(EMOJI).filter((name) => name.includes(q))
  const rank = (name: string) => (name === q ? 0 : name.startsWith(q) ? 1 : 2)
  return [...new Set(names.toSorted((a, b) => rank(a) - rank(b)).map((name) => emoji[name]!))]
}
