import { useLayoutEffect } from "react"
import { Button } from "@/components/ui/button"
import { actAnswered } from "@/hooks/use-aimed"

/**
 * Beside a form for a text that others may write too: somebody else's came in
 * while the reader wrote. The page shows `theirs` above the form, and saving
 * replaces it, so a click that was on its way when it came in does not count.
 * "" while there is none.
 */
export function Overtaken({ theirs, onUse }: { theirs: string; onUse: () => void }) {
  useLayoutEffect(() => {
    if (theirs) actAnswered()
  }, [theirs])
  return (
    <div role="status" className="flex flex-col items-start gap-2 empty:hidden">
      {theirs ? (
        <>
          <p>This was changed while you were writing. The new text is above. Saving yours replaces it.</p>
          <Button type="button" variant="outline" onClick={onUse}>
            Use the new text instead
          </Button>
        </>
      ) : null}
    </div>
  )
}
