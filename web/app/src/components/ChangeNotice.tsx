import { useEffect, useRef } from "react"
import type { UseQueryResult } from "@tanstack/react-query"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { type Watched, useNewer } from "@/hooks/use-newer"

const ID = "changed"

/**
 * Says in the corner that what the page shows has changed since the page read
 * it, with a button that shows the new text (WL-REQ-1997). Once for each change:
 * a notice the reader dismissed stays away until the next one. `name` is the
 * subject's ref. Render it only while `shown` has its data.
 */
export function ChangeNotice<T>({ shown, watched, name }: { shown: UseQueryResult<T>; watched: Watched<T>; name: string }) {
  const { change, settled, reload } = useNewer(shown, watched)
  const said = useRef<string>(undefined)
  const act = useRef(reload)
  useEffect(() => {
    act.current = reload
  })
  useEffect(() => {
    if (!settled || change === said.current) return
    said.current = change
    if (change === undefined) return void toast.dismiss(ID)
    // New words each time, or a screen reader passes over a change to a subject whose notice still stands
    toast(<span key={Date.now()}>{name} has changed since you opened it.</span>, {
      id: ID,
      duration: Infinity,
      closeButton: true,
      action: (
        <Button type="button" size="sm" variant="outline" className="ml-auto" onClick={() => act.current()}>
          Reload
        </Button>
      ),
    })
  }, [change, settled, name])
  useEffect(() => () => void toast.dismiss(ID), [])
  return null
}
