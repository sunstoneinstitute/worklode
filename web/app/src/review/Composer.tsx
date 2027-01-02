import { useEffect, useRef } from "react"
import { ChevronRightIcon, CloseIcon } from "@/components/icons"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { Refusal } from "@/components/view/refusal"
import { useAimed } from "@/hooks/use-aimed"
import { cn } from "cn"
import type { LineTarget } from "./change"
import { useChangeReview } from "./context"
import { outlineButton, primaryButton } from "./styles"

const SENT: Record<string, string> = { change_request: "Change requested", question: "Question sent", note: "Note added" }

/** What the form focuses as it appears: its text, or the arrow that moved it here */
export type ComposerFocus = "text" | "up" | "down" | null

/**
 * The comment form under a line. The arrows move it a line at a time, for a
 * tap that missed. The three buttons say what the comment asks, so there is no
 * kind to choose first and forget.
 */
export function Composer({ target, blob, onMove, focus, onClose }: {
  target: LineTarget
  /** The file's blob id in the diff */
  blob?: string
  /** Moves the form a line up or down, or null at the end of the diff */
  onMove: { up: (() => void) | null; down: (() => void) | null }
  focus: ComposerFocus
  /** Closes the form and puts focus back on the line */
  onClose: () => void
}) {
  const { drafts, setDrafts, opening, announce } = useChangeReview()
  const form = useRef<HTMLFormElement>(null)
  // A tap on another line moves the whole page under the thumb
  const aimed = useAimed("comment")
  useEffect(() => {
    if (!focus) return
    const arrow = form.current?.querySelector<HTMLElement>(`[data-way="${focus}"]:not(:disabled)`)
    ;(arrow ?? form.current?.querySelector("textarea"))?.focus()
  }, [focus])

  const send = (intent: string) => {
    if (!aimed()) return
    const body = drafts.comment.trim()
    void opening.send(`Comment on ${target.path}:${target.line}`, { anchor: { repo: target.repo, path: target.path, side: target.side, line: target.line, anchor_text: target.text }, blob, intent, body }).then((result) => {
      if (result !== "sent") return
      announce(SENT[intent])
      // Text typed since then is the next comment, and keeps its form
      setDrafts((d) => (d.comment.trim() === body ? { ...d, comment: "", target: null } : d))
      if (form.current?.querySelector("textarea")?.value.trim() === body) onClose()
    })
  }
  const close = () => {
    if (!opening.busy) opening.clear()
    onClose()
  }
  const blocked = !drafts.comment.trim() || opening.busy

  return (
    <form
      ref={form}
      aria-label="New comment"
      className="flex flex-col gap-3"
      onSubmit={(e) => e.preventDefault()}
      onKeyDown={(e) => {
        if (e.key === "Escape") close()
      }}
    >
      <div className="flex items-center">
        <p className="min-w-0 flex-1 font-medium">
          Comment on {target.side === "deletions" ? "deleted line" : "line"} {target.line}
        </p>
        {(["up", "down"] as const).map((way) => (
          <Button
            key={way}
            data-way={way}
            type="button"
            variant="ghost"
            aria-label={`Move one line ${way}`}
            className="size-11"
            disabled={!onMove[way]}
            onClick={() => onMove[way]?.()}
          >
            <ChevronRightIcon className={way === "up" ? "-rotate-90" : "rotate-90"} />
          </Button>
        ))}
        <Button type="button" variant="ghost" aria-label="Close the comment form" className="-mr-2 size-11" onClick={close}>
          <CloseIcon />
        </Button>
      </div>
      <Textarea aria-label="Comment" className="min-h-24" value={drafts.comment} onChange={(e) => setDrafts((d) => ({ ...d, comment: e.target.value }))} />
      {opening.failed ? <Refusal error={opening.failed} /> : null}
      <div className="grid grid-cols-2 gap-2 sm:flex">
        <Button type="button" className={cn(primaryButton, "col-span-2")} disabled={blocked} onClick={() => send("change_request")}>
          Request a change
        </Button>
        <Button type="button" variant="outline" className={outlineButton} disabled={blocked} onClick={() => send("question")}>
          Ask a question
        </Button>
        <Button type="button" variant="outline" className={outlineButton} disabled={blocked} onClick={() => send("note")}>
          Add a note
        </Button>
      </div>
    </form>
  )
}
