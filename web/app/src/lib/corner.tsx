import { toast } from "sonner"
import { isSignedOut, isUnanswered, onceRecorded } from "@/api/queries"
import { Why } from "@/components/view/why"

// The corner of the window, for what became of a write whose own place on the
// page cannot say it. A line there stays until the reader dismisses it, acts
// again or goes to another page. What they had typed stays on the page itself
// (`KeepWritten`).

/** The toasts of failures */
const shown = new Set<string | number>()

/** The reader acts again or goes to another page, so what became of the last act is no news */
export function dismissRefusals() {
  for (const id of shown) toast.dismiss(id)
  shown.clear()
}

function show(title: string, error: Error) {
  const id = toast.error(title, { description: <Why error={error} />, duration: Infinity, closeButton: true })
  shown.add(id)
  return id
}

/** Keeps a failure whose control has left the page, until it turns out that the write was recorded. `act` names the act in full: "Accept WL-REQ-12 v3". */
export function keepRefusal(act: string, error: Error) {
  const id = show(isUnanswered(error) ? `No clear answer to “${act}”` : isSignedOut(error) ? `“${act}” was not recorded` : `“${act}” was refused`, error)
  onceRecorded(error, () => {
    toast.dismiss(id)
    shown.delete(id)
  })
}

/** Says that a write failed. `act` completes "Couldn't ...": "create the task". When the session has ended, SessionNotice says it for every write. */
export function tellFailure(act: string, error: Error) {
  if (isSignedOut(error)) return
  show(isUnanswered(error) ? `No clear answer when trying to ${act}` : `Couldn't ${act}`, error)
}
