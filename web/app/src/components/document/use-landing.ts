import { useEffect, useRef, useState } from "react"
import { useElementScrollRestoration, useRouterState } from "@tanstack/react-router"

/** The element a URL fragment names. An old link may carry the fragment percent-encoded. */
export function hashElement(hash: string) {
  let id = hash
  try {
    id = decodeURIComponent(hash)
  } catch {
    // Not an encoding: the text itself is the id
  }
  return id ? document.getElementById(id) : null
}

const MOVES = ["wheel", "touchmove", "keydown", "pointerdown"]

/**
 * Scrolls a long text that arrives in parts to where it was asked for: the
 * element the URL fragment names, or on Back the place the reader left. It
 * scrolls again each time `stage` changes, because the text arriving above
 * pushes the place down, until the reader moves the page.
 * `anchor` is where to go when no element has the fragment as its id.
 */
export function useLanding(stage: unknown, anchor = "") {
  const hash = useRouterState({ select: (state) => state.location.hash })
  const saved = useElementScrollRestoration({ getElement: () => window })
  const [left] = useState(() => (saved ? { y: saved.scrollY, hash } : undefined))
  const moved = useRef<string>(undefined)
  useEffect(() => {
    const stop = () => {
      moved.current = hash
    }
    for (const type of MOVES) addEventListener(type, stop, { passive: true })
    return () => {
      for (const type of MOVES) removeEventListener(type, stop)
    }
  }, [hash])
  useEffect(() => {
    if (moved.current === hash) return
    if (left?.hash === hash) scrollTo(0, left.y)
    else (hashElement(hash) ?? hashElement(anchor))?.scrollIntoView()
  }, [anchor, hash, left, stage])
}
