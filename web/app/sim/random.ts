/** Seeded random numbers (mulberry32), so a session replays from its seed */
export function random(seed: number) {
  let a = seed >>> 0
  const next = () => {
    a = (a + 0x6d2b79f5) >>> 0
    let t = Math.imul(a ^ (a >>> 15), 1 | a)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
  const below = (n: number) => Math.floor(next() * n)
  return {
    next,
    below,
    pick: <T,>(list: readonly T[]): T => list[below(list.length)],
    chance: (p: number) => next() < p,
    /** Picks a key by its weight */
    weighted: <K extends string>(weights: Partial<Record<K, number>>): K => {
      const entries = Object.entries(weights) as [K, number][]
      let at = next() * entries.reduce((sum, [, w]) => sum + w, 0)
      return (entries.find(([, w]) => (at -= w) < 0) ?? entries[0])[0]
    },
  }
}

export type Random = ReturnType<typeof random>
