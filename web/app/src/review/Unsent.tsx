import { useEffect, useRef } from "react"
import type { ReviewThread } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Refusal } from "@/components/view/refusal"
import { copyWords } from "@/lib/copy-words"
import { focusIsLost } from "@/lib/focus"
import { useChangeReview } from "./context"
import { outlineButton } from "./styles"

/**
 * What somebody typed that has no form on the page: the comment form was
 * closed or its line left the diff, somebody settled the thread of a reply, or
 * the review closed. It stays until they discard it.
 */
export function Unsent({ threads, placed, deciding }: {
  threads: ReviewThread[]
  /** The comment form shows, so the comment is no concern of this */
  placed: boolean
  /** The page takes comments and a verdict now */
  deciding: boolean
}) {
  const { writable, drafts, setDrafts, opening } = useChangeReview()
  const left: { label: string; text: string; why: string; discard: () => void }[] = []
  const { target } = drafts
  if (drafts.comment.trim() && !placed) {
    left.push({
      label: target ? `Comment on line ${target.line} of ${target.path}` : "Comment",
      text: drafts.comment,
      why: deciding ? `${target ? "The line is no longer in the diff. " : ""}Tap a line to put your comment on it.` : "",
      discard: () => {
        opening.clear()
        setDrafts((d) => ({ ...d, comment: "", target: null }))
      },
    })
  }
  for (const [id, text] of Object.entries(drafts.replies)) {
    const thread = threads.find((t) => String(t.id) === id)
    if (!text.trim() || (writable && thread?.status === "open")) continue
    left.push({
      label: `Reply on ${thread?.anchor?.path ?? "a comment"}${thread?.anchor?.line ? `:${thread.anchor.line}` : ""}`,
      text,
      why: writable ? "The comment was settled before you sent this." : "",
      discard: () => setDrafts((d) => ({ ...d, replies: Object.fromEntries(Object.entries(d.replies).filter(([other]) => other !== id)) })),
    })
  }
  if (drafts.note.trim() && !deciding) {
    left.push({ label: "Note with your verdict", text: drafts.note, why: "", discard: () => setDrafts((d) => ({ ...d, note: "" })) })
  }

  // A form that somebody else's act took away took the keyboard's place with it. A comment form that its reader closed did not.
  const box = useRef<HTMLElement>(null)
  const taken = left.length - Number(deciding && !!drafts.comment.trim() && !placed)
  const before = useRef(taken)
  useEffect(() => {
    if (taken > before.current && focusIsLost()) box.current?.focus()
    before.current = taken
  }, [taken])

  if (!left.length) return null
  return (
    <section ref={box} tabIndex={-1} aria-label="Not sent" className="flex flex-col gap-4 rounded-lg border bg-surface p-3 text-sm outline-none">
      <h2 className="font-medium">{writable ? "Not sent" : "Not sent before the review closed"}</h2>
      {left.map(({ label, text, why, discard }) => (
        <div key={label} className="flex flex-col gap-2">
          <p className="[overflow-wrap:anywhere]">{label}</p>
          <blockquote className="border-l-2 border-divider-line/50 pl-3 whitespace-pre-wrap [overflow-wrap:anywhere]">{text}</blockquote>
          {why ? <p>{why}</p> : null}
          {opening.failed && text === drafts.comment ? <Refusal error={opening.failed} /> : null}
          <div className="flex gap-2">
            <Button type="button" variant="outline" className={outlineButton} onClick={() => void copyWords([{ text }])}>
              Copy it
            </Button>
            <Button type="button" variant="outline" className={outlineButton} onClick={discard}>
              Discard it
            </Button>
          </div>
        </div>
      ))}
    </section>
  )
}
