import type { ReactNode } from "react"
import type { BodyLock } from "@/api/mutations"
import { Button } from "@/components/ui/button"

/** What a page says while it waits for somebody else's lock: `held`, and once it is free that the text can be edited */
export function LockedNote({ lock, held, onEdit }: { lock: BodyLock; held: ReactNode; onEdit: () => void }) {
  return (
    <div role="status" className="flex flex-wrap items-center gap-4 text-sm">
      {lock.holder ? (
        <p>{held}</p>
      ) : (
        <>
          <p>Nobody is editing this any more.</p>
          <Button type="button" variant="outline" onClick={onEdit}>
            Edit it
          </Button>
        </>
      )}
    </div>
  )
}
