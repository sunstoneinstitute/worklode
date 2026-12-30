import { useEffect, useRef } from "react"
import { useRouterState } from "@tanstack/react-router"

/**
 * The id the URL's fragment names. The router scrolls to it when the element
 * is already there; on a page whose rows arrive later, this does so once they
 * have (`ready`).
 */
export function useHashTarget(ready: boolean) {
  const hash = useRouterState({ select: (state) => state.location.hash })
  const waiting = useRef(!ready)
  useEffect(() => {
    if (!ready || !waiting.current) return
    waiting.current = false
    if (hash) document.getElementById(hash)?.scrollIntoView()
  }, [ready, hash])
  return hash
}
