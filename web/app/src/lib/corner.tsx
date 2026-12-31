import { toast } from "sonner"
import { isSignedOut, isUnanswered } from "@/api/queries"
import { Why } from "@/components/view/why"
import { Words } from "@/components/view/words"

// The corner of the window, for what became of a write whose own place on the
// page cannot say it. A line there stays until the reader dismisses it, acts
// again or goes to another page.

/** The toasts of failures, each with whether it holds words of the reader's own */
const shown = new Map<string | number, boolean>()

/** The reader acts again, so what became of the last act is no news. Words of their own stay, unless they are leaving. */
export function dismissRefusals({ leaving = false } = {}) {
  for (const [id, words] of shown) {
    if (words && !leaving) continue
    toast.dismiss(id)
    shown.delete(id)
  }
}

function show(title: string, error: Error | undefined, words = "") {
  const description = (
    <>
      {error ? <Why error={error} /> : "It is no longer open here. Somebody else may have been first."}
      {words ? <Words text={words} /> : null}
    </>
  )
  shown.set(toast.error(title, { description, duration: Infinity, closeButton: true }), words !== "")
}

/** Keeps a failure whose control has left the page, with what the reader had typed there. `act` names the act in full: "Accept WL-REQ-12 v3". */
export function keepRefusal(act: string, error: Error, words?: string) {
  show(isUnanswered(error) ? `No clear answer to “${act}”` : isSignedOut(error) ? `“${act}” was not recorded` : `“${act}” was refused`, error, words)
}

/** Keeps what the reader was typing when its form left the page before they sent it */
export function keepWords(act: string, words: string) {
  show(`“${act}” was not sent`, undefined, words)
}

/** Says that a write failed. `act` completes "Couldn't ...": "create the task". When the session has ended, SessionNotice says it for every write. */
export function tellFailure(act: string, error: Error) {
  if (isSignedOut(error)) return
  show(isUnanswered(error) ? `No clear answer when trying to ${act}` : `Couldn't ${act}`, error)
}
