import { useState } from "react"
import { actAnswered } from "@/hooks/use-aimed"

/**
 * The version the reader has seen. When the page refreshes to a newer one,
 * `changed` turns true and deciding waits until the reader says they read the
 * change: an approval must never cover something its approver did not see.
 * A change that is all the reader's own (`ownChange`) counts as seen.
 *
 * For a page that shows the thing itself and is read again under its reader: a
 * dossier, a deliverable. Where the thing is read elsewhere, there is no change
 * to point at, and `useAsRead` sends what stood here instead.
 */
export function useSeenVersion(version: string, ownChange: (since: string) => boolean = () => false) {
  const [seen, setSeen] = useState(version)
  const own = seen !== version && ownChange(seen)
  if (own) setSeen(version)
  return {
    seen,
    changed: seen !== version && !own,
    markSeen: () => {
      setSeen(version)
      // The notice goes, and what stood under it moves up
      actAnswered()
    },
  }
}
