import { type Ref, useId, useRef, useState } from "react"
import { useOpenThread, useReplyThread, useResolveThread } from "@/api/mutations"
import type { ReviewThread, ThreadSubject } from "@/api/queries"
import { AppLink } from "@/components/view/app-link"
import { People } from "@/components/view/names"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Label } from "@/components/ui/label"
import { Textarea } from "@/components/ui/textarea"
import { useSend } from "@/hooks/use-send"
import { cn } from "cn"
import type { SelectionAnchor } from "./threads"

/** Thread intents (WL-REQ-1318) */
const INTENTS = { note: "Note", change_request: "Change request", question: "Question" } as const
type Intent = keyof typeof INTENTS

/** The text a comment is on, and the version of the subject that its bytes count into */
type Place = SelectionAnchor & { version: number }
const samePlace = (a: Place, b: Place) => a.version === b.version && a.start === b.start && a.end === b.end

/**
 * A subject's threads: each with its quote, intent, replies and resolution.
 * An obsolete thread is listed struck through, never hidden (WL-REQ-1317).
 * `pending` is the selection a new thread would anchor to. A form with words in
 * it stays on the text it was started on, whatever is selected since, until its
 * writer sends it, cancels it or moves it. `onDone` says that the form is
 * finished with the selection. `readOnly` is for a viewer who is not signed in:
 * the threads without the forms. `comparing` says the body shows its changes, or
 * drafts in place, where a selection has no place in the stored text
 * (WL-REQ-1912, WL-REQ-1924). `sections` names the headings on the page by their
 * anchor, so a comment links to the one it is about. `reading` says the body is
 * a BodyView, where BodyKeys selects the text.
 */
export function CommentPanel({
  ref,
  subject,
  version,
  threads,
  pending,
  onDone,
  readOnly = false,
  comparing = false,
  sections,
  reading = false,
}: {
  ref?: Ref<HTMLElement>
  subject: ThreadSubject
  version: number
  threads: ReviewThread[]
  pending: SelectionAnchor | null
  onDone: () => void
  readOnly?: boolean
  comparing?: boolean | "drafts"
  sections?: Record<string, string>
  reading?: boolean
}) {
  const heading = useRef<HTMLHeadingElement>(null)
  const open = useOpenThread()
  const { sending, send } = useSend()
  const [intent, setIntent] = useState<Intent>("note")
  const [body, setBody] = useState("")
  /** The text the words are on, from the first of them */
  const [on, setOn] = useState<Place | null>(null)
  const place = pending && { ...pending, version }
  const [selected, setSelected] = useState({ pending, place })
  if (pending !== selected.pending) {
    setSelected({ pending, place })
    if (!body.trim()) setOn(null)
  }
  const current = comparing ? null : selected.place
  const anchor = on ?? current

  function close() {
    setBody("")
    setIntent("note")
    setOn(null)
    onDone()
    heading.current?.focus({ preventScroll: true })
  }

  async function submit(openOn: number, { start, end, quote, version }: Place) {
    const input = { anchor: { [subject.kind]: subject.id, version, byte_start: start, byte_end: end, quote }, intent, body }
    if (await send(() => open.mutateAsync({ doc: openOn, input }))) close()
  }

  return (
    <section ref={ref} aria-label="Comments" className="flex flex-col gap-4 text-sm">
      <h2 ref={heading} tabIndex={-1} className="font-medium outline-none">
        Comments
      </h2>
      {readOnly ? (
        <p>Sign in to comment.</p>
      ) : subject.openOn === undefined ? (
        <p>No document arranges this rule, so it takes no comments yet.</p>
      ) : anchor ? (
        <Composer
          quote={anchor.quote}
          version={anchor.version === version ? undefined : anchor.version}
          intent={intent}
          onIntent={setIntent}
          body={body}
          onBody={(words) => {
            setBody(words)
            setOn(anchor)
          }}
          onMove={current && !samePlace(current, anchor) ? () => setOn(current) : undefined}
          sending={sending}
          onSubmit={() => void submit(subject.openOn!, anchor)}
          onCancel={close}
        />
      ) : comparing ? (
        <p className="text-text-primary/70">To comment on the text, show it without the {comparing === "drafts" ? "drafts" : "changes"}.</p>
      ) : (
        <p className="text-text-primary/70">
          Select text in the body to comment on it. A comment anchors to the text as loaded.
          {reading ? (
            <span className="pointer-coarse:hidden"> With the keyboard, press Tab until the text has the frame, move with the arrow keys, select with Shift, then press Enter.</span>
          ) : null}
        </p>
      )}
      {threads.length === 0 && (readOnly || subject.openOn !== undefined) ? <p className="text-text-primary/70">No comments yet.</p> : null}
      <ul className="flex flex-col gap-3">
        {threads.map((thread) => (
          <ThreadItem key={thread.id} thread={thread} readOnly={readOnly} sections={sections} />
        ))}
      </ul>
    </section>
  )
}

function Composer({
  quote,
  version,
  intent,
  onIntent,
  body,
  onBody,
  onMove,
  sending,
  onSubmit,
  onCancel,
}: {
  quote: string
  /** Set when the text is of another version than the one on the page */
  version?: number
  intent: Intent
  onIntent: (intent: Intent) => void
  body: string
  onBody: (body: string) => void
  /** Moves the comment to the text selected since. Absent when there is none. */
  onMove?: () => void
  sending: boolean
  onSubmit: () => void
  onCancel: () => void
}) {
  const box = useRef<HTMLTextAreaElement>(null)
  const quoted = useId()
  return (
    <form
      aria-label="New comment"
      aria-describedby={quoted}
      aria-busy={sending}
      className="flex flex-col gap-2 rounded-lg border p-3"
      onSubmit={(e) => {
        e.preventDefault()
        if (body.trim()) onSubmit()
      }}
    >
      <div id={quoted} className="flex flex-col gap-1">
        <p className="text-text-primary/70">On this text{version === undefined ? "" : ` of version ${version}`}:</p>
        <blockquote className="border-l-2 pl-2 wrap-anywhere whitespace-pre-wrap">{quote}</blockquote>
      </div>
      <div role="status" className="flex flex-col items-start gap-2 empty:hidden">
        {onMove ? (
          <>
            <p>You have selected other text. This comment stays on the text above.</p>
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={sending}
              onClick={() => {
                onMove()
                box.current?.focus()
              }}
            >
              Comment on the new selection instead
            </Button>
          </>
        ) : null}
      </div>
      <Label htmlFor="thread-intent">Intent</Label>
      <select
        id="thread-intent"
        className="rounded-lg border border-input bg-transparent p-2"
        value={intent}
        disabled={sending}
        onChange={(e) => onIntent(e.target.value as Intent)}
      >
        {Object.entries(INTENTS).map(([value, label]) => (
          <option key={value} value={value}>
            {label}
          </option>
        ))}
      </select>
      <Label htmlFor="thread-body">Comment</Label>
      <Textarea ref={box} id="thread-body" value={body} readOnly={sending} onChange={(e) => onBody(e.target.value)} />
      <div className="flex flex-wrap gap-2">
        <Button type="submit" disabled={!body.trim() || sending}>
          Comment
        </Button>
        <Button type="button" variant="outline" disabled={sending} onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  )
}

/** One thread. `readOnly` drops the reply and resolve forms (the review page, WL-REQ-1775). */
export function ThreadItem({ thread, readOnly = false, sections }: { thread: ReviewThread; readOnly?: boolean; sections?: Record<string, string> }) {
  const [reply, setReply] = useState("")
  const write = useReplyThread()
  const resolve = useResolveThread()
  const { sending, send } = useSend()
  const open = thread.status === "open"
  const id = thread.id ?? 0
  const quote = thread.anchor?.quote
  const section = thread.anchor?.doc_anchor
  return (
    <li data-thread-id={id} data-status={thread.status} className={cn("flex flex-col gap-2 rounded-lg border p-3", thread.status === "obsolete" && "line-through opacity-70")}>
      {quote ? <blockquote className="border-l-2 pl-2 whitespace-pre-wrap">{quote}</blockquote> : null}
      <div className="flex flex-wrap items-center gap-2">
        {section ? (
          <span className="min-w-0 basis-full wrap-anywhere">{sections?.[section] ? <AppLink href={`#${section}`}>{sections[section]}</AppLink> : `Section ${section}`}</span>
        ) : null}
        <Badge variant="secondary">{INTENTS[thread.intent as Intent] ?? thread.intent}</Badge>
        {thread.status === "resolved" ? (
          <span>
            Resolved
            {thread.resolved_by ? (
              <>
                {" "}
                by <People ids={[thread.resolved_by]} />
              </>
            ) : null}
          </span>
        ) : (
          <span>{thread.status}</span>
        )}
      </div>
      {(thread.messages ?? []).map((m) => (
        <p key={m.id}>
          <span className="font-medium"><People ids={[m.author]} /></span> {m.body}
        </p>
      ))}
      {/* Somebody may close it while a reply is being written */}
      {!readOnly && (open || reply.trim()) ? (
        <form
          aria-label={`Reply to thread ${id}`}
          aria-busy={sending}
          className="flex flex-col gap-2"
          onSubmit={(e) => {
            e.preventDefault()
            if (open && reply.trim()) void send(() => write.mutateAsync({ thread: id, body: reply })).then((sent) => sent && setReply(""))
          }}
        >
          {open ? null : <p role="status">This comment is closed and takes no reply. What you wrote is still here to copy.</p>}
          <Textarea aria-label="Reply" value={reply} readOnly={sending} onChange={(e) => setReply(e.target.value)} />
          {open ? (
            <div className="flex gap-2">
              <Button type="submit" size="sm" disabled={!reply.trim() || sending}>
                Reply
              </Button>
              <Button type="button" size="sm" variant="outline" disabled={sending} onClick={() => void send(() => resolve.mutateAsync(id))}>
                Resolve
              </Button>
            </div>
          ) : null}
        </form>
      ) : null}
    </li>
  )
}
