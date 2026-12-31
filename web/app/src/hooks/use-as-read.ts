import { useState } from "react"
import { notifyManager } from "@tanstack/react-query"

/**
 * Keeps what a page first showed of something that others can change, for an
 * act that sends it back. A list reads itself again when its window gets the
 * focus, which is when its reader comes back from the pull request or the
 * document. What came in then is not what they read.
 *
 * `follow` takes each new value: while a page that opened on an older copy is
 * still loading, and on a page that shows the text itself. The second result
 * takes the newest value once, after a refusal that said what changed.
 */
export function useAsRead<T>(value: T, follow: boolean): [T, () => void] {
  const [read, setRead] = useState({ value, follow })
  if (read.follow && (read.value !== value || !follow)) setRead({ value, follow })
  // A query tells its components of new data only after the write that asked
  // for it has settled, so this waits for its turn behind that
  return [read.value, () => notifyManager.schedule(() => setRead((last) => ({ ...last, follow: true })))]
}
