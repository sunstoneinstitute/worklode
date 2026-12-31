import type { ReactNode } from "react"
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

function show(title: string, why: ReactNode, words = "") {
  const description = (
    <>
      {why}
      {words ? <Words text={words} /> : null}
    </>
  )
  const id = toast.error(title, { description, duration: Infinity, closeButton: true })
  shown.set(id, words !== "")
  return id
}

/** Keeps a failure whose control has left the page, with what the reader had typed there. `act` names the act in full: "Accept WL-REQ-12 v3". */
export function keepRefusal(act: string, error: Error, words?: string) {
  return show(isUnanswered(error) ? `No clear answer to “${act}”` : isSignedOut(error) ? `“${act}” was not recorded` : `“${act}” was refused`, <Why error={error} />, words)
}

/** Takes one of those back. False when its reader had closed it already. */
export function takeBack(id: string | number) {
  const open = toast.getToasts().some((one) => one.id === id)
  toast.dismiss(id)
  shown.delete(id)
  return open
}

/** Keeps what the reader was typing when its form left the page before they sent it */
export function keepWords(act: string, words: string) {
  show(`“${act}” was not sent`, "It is no longer open here. Somebody else may have been first.", words)
}

/** Keeps what the reader typed after sending, when what they had sent turned out to be recorded */
export function keepLaterWords(act: string, words: string) {
  show(`“${act}” was recorded without your last changes`, "This is what you typed since you sent it.", words)
}

/** Says that a write failed. `act` completes "Couldn't ...": "create the task". When the session has ended, SessionNotice says it for every write. */
export function tellFailure(act: string, error: Error) {
  if (isSignedOut(error)) return
  show(isUnanswered(error) ? `No clear answer when trying to ${act}` : `Couldn't ${act}`, <Why error={error} />)
}
