/** Says, when a focus move is due, whether the page may make it */
export type FreeFocus = () => boolean

/**
 * For a focus move that comes later than the act it belongs to. Call this when
 * the act starts, and ask what it returns at the very moment of the move. The
 * page may move the focus only when that is still where it was, or gone with
 * what held it. Somebody who went on to another field stays there.
 */
export function watchFocus(): FreeFocus {
  const from = document.activeElement
  return () => {
    const at = document.activeElement
    return at === from || at === null || at === document.body
  }
}

/** A `ref` for what takes the focus over from something that just left the page, unless it is elsewhere by now */
export function takeLostFocus(element: HTMLElement | null) {
  if (document.activeElement === document.body) element?.focus()
}
