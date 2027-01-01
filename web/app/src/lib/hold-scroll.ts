/** What a reader does to move the page */
export const MOVES = ["wheel", "touchmove", "keydown", "pointerdown"]

/** A text that has loaded still has to be compared and drawn */
const DRAWN_MS = 1_500

/**
 * Keeps the window where it is while a text on it is drawn anew: the page is
 * short for a moment, and the new text jumps to the place the address names.
 * Ends soon after `release`, which it returns, or when the reader moves the page.
 */
export function holdScroll() {
  const y = window.scrollY
  const hold = () => window.scrollTo(0, y)
  const resized = new ResizeObserver(hold)
  resized.observe(document.body)
  const end = () => {
    resized.disconnect()
    removeEventListener("scroll", hold)
    for (const type of MOVES) removeEventListener(type, end)
  }
  addEventListener("scroll", hold)
  for (const type of MOVES) addEventListener(type, end, { passive: true })
  return () => void setTimeout(end, DRAWN_MS)
}
