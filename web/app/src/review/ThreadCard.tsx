import { useRef, useState } from "react"
import { formatDistanceToNow } from "date-fns"
import { cn } from "cn"
import { useReplyChangeThread, useResolveChangeThread } from "@/api/changereview"
import type { ReviewThread } from "@/api/queries"
import { ArrowRightIcon, CheckIcon } from "@/components/icons"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { badgeStyle } from "@/components/ui/data-table/cells"
import { Textarea } from "@/components/ui/textarea"
import { useChangeReview } from "./context"
import { Prose } from "./Prose"
import { outlineButton, primaryButton, quietButton } from "./styles"

const INTENTS: Record<string, { label: string; colorVar?: string }> = {
  change_request: { label: "Must change", colorVar: "--color-accent-warn" },
  question: { label: "Question", colorVar: "--color-highlight" },
  note: { label: "Note" },
}

export function When({ at }: { at: string | null | undefined }) {
  if (!at) return null
  return (
    <time dateTime={at} title={new Date(at).toLocaleString()}>
      {formatDistanceToNow(new Date(at), { addSuffix: true })}
    </time>
  )
}

export function FormError({ error, what }: { error: Error | null; what: string }) {
  return error ? (
    <p role="alert" className="rounded-md bg-destructive/10 p-2 text-text-primary [overflow-wrap:anywhere]">
      {what} {error.message}
    </p>
  ) : null
}

/**
 * One thread: what it asks, its messages, and reply and resolve while it is
 * open. In the findings it names its line, and `onJump` goes there; a thread
 * whose line is not in the diff quotes the line instead.
 */
export function ThreadCard({ thread, located = false, onJump, onResolved }: {
  thread: ReviewThread
  /** The card sits under its line, so it need not name it */
  located?: boolean
  onJump?: () => void
  /** Runs after a resolve, when this card may be gone, to put focus somewhere */
  onResolved: () => void
}) {
  const { id: reviewId, writable, drafts, setDrafts, nameOf, announce } = useChangeReview()
  const id = thread.id ?? 0
  const reply = drafts.replies[id]
  const setReply = (text: string | undefined) =>
    setDrafts((d) => {
      const { [id]: _, ...others } = d.replies
      return { ...d, replies: text === undefined ? others : { ...others, [id]: text } }
    })
  const [writing, setWriting] = useState(!!reply)
  const replyButton = useRef<HTMLButtonElement>(null)
  // Set by a tap on Reply, so a reply restored from the draft takes no focus
  const opened = useRef(false)
  const sendReply = useReplyChangeThread(reviewId)
  const resolve = useResolveChangeThread(reviewId)
  const open = thread.status === "open"
  const intent = INTENTS[thread.intent ?? ""] ?? { label: thread.intent }
  const a = thread.anchor ?? {}
  const where = `${a.path}:${a.line}`

  return (
    <article
      data-thread-id={id}
      aria-label={`${intent.label} by ${nameOf(thread.author)} on ${where}`}
      className={cn(
        "flex flex-col gap-2 rounded-lg border bg-surface p-3 text-sm",
        open && thread.intent === "change_request" && "border-l-4 border-l-(--color-accent-warn)",
      )}
    >
      <header className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <Badge {...badgeStyle({ value: "", label: intent.label ?? "", colorVar: intent.colorVar })}>{intent.label}</Badge>
        {open ? null : <Badge variant="outline">{thread.status === "resolved" ? "Resolved" : "Line is gone"}</Badge>}
        <span className="text-xs text-muted-foreground">
          {nameOf(thread.author)} <When at={thread.created_at} />
        </span>
      </header>
      {located ? null : onJump ? (
        <button type="button" onClick={onJump} className="-mx-1 flex min-h-11 cursor-pointer items-center gap-2 rounded-md px-1 text-left hover:bg-muted">
          <span className="min-w-0 flex-1 font-mono text-xs underline underline-offset-2 [overflow-wrap:anywhere]">{where}</span>
          <ArrowRightIcon size={18} />
          <span className="sr-only">Show in the diff</span>
        </button>
      ) : (
        <div className="flex flex-col gap-1">
          <p className="font-mono text-xs [overflow-wrap:anywhere]">{where}</p>
          <p className="text-xs text-muted-foreground">This line is not in the diff shown here. It read:</p>
          <pre className="rounded-md bg-muted p-2 font-mono text-xs whitespace-pre-wrap [overflow-wrap:anywhere]">{a.anchor_text}</pre>
        </div>
      )}
      {(thread.messages ?? []).map((m, i) => (
        <div key={m.id} className={cn(i > 0 && "border-l-2 pl-3")}>
          {i > 0 ? (
            <p className="text-xs text-muted-foreground">
              <span className="font-medium text-text-primary">{nameOf(m.author)}</span> <When at={m.created_at} />
            </p>
          ) : null}
          <Prose text={m.body ?? ""} />
        </div>
      ))}
      {thread.status === "resolved" && thread.resolved_by ? (
        <p className="text-xs text-muted-foreground">
          {nameOf(thread.resolved_by)} resolved it <When at={thread.resolved_at} />
        </p>
      ) : null}
      {!open || !writable ? null : writing ? (
        <form
          aria-label={`Reply on ${where}`}
          className="flex flex-col gap-2"
          onSubmit={(e) => {
            e.preventDefault()
            void sendReply.send({ thread: id, body: reply ?? "" }).then((result) => {
              if (result !== "sent") return
              setReply(undefined)
              setWriting(false)
              announce("Reply sent")
              requestAnimationFrame(() => replyButton.current?.focus())
            })
          }}
        >
          <Textarea
            ref={(el) => {
              if (el && opened.current) el.focus()
              opened.current = false
            }}
            aria-label="Your reply" value={reply ?? ""}
            onChange={(e) => setReply(e.target.value)}
          />
          <FormError error={sendReply.error} what="Your reply was not sent:" />
          <div className="flex gap-2">
            <Button type="submit" className={primaryButton} disabled={!reply?.trim() || sendReply.busy}>
              {sendReply.busy ? "Sending" : "Send reply"}
            </Button>
            <Button
              type="button"
              variant="ghost"
              className={quietButton}
              onClick={() => {
                setWriting(false)
                requestAnimationFrame(() => replyButton.current?.focus())
              }}
            >
              Close
            </Button>
          </div>
        </form>
      ) : (
        <>
          <FormError error={resolve.error} what="Not resolved:" />
          <div className="flex gap-2">
            <Button
              ref={replyButton}
              variant="outline"
              className={outlineButton}
              onClick={() => {
                opened.current = true
                setWriting(true)
              }}
            >
              Reply
            </Button>
            <Button
              variant="ghost"
              className={quietButton}
              disabled={resolve.busy}
              onClick={() =>
                void resolve.send(id).then((result) => {
                  if (result !== "sent") return
                  announce("Resolved")
                  requestAnimationFrame(onResolved)
                })
              }
            >
              <CheckIcon size={18} />
              Resolve
            </Button>
          </div>
        </>
      )}
    </article>
  )
}
