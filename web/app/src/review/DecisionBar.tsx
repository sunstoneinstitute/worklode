import { type ReactNode, useRef, useState } from "react"
import type { Review, ReviewThread } from "@/api/queries"
import { type ReviewPull, useSubmitRound } from "@/api/changereview"
import { Button } from "@/components/ui/button"
import { Label } from "@/components/ui/label"
import { Sheet, SheetContent, SheetDescription, SheetTitle } from "@/components/ui/sheet"
import { Textarea } from "@/components/ui/textarea"
import { Refusal } from "@/components/view/refusal"
import { useAimed } from "@/hooks/use-aimed"
import { ClosedByReader } from "@/hooks/use-refusal"
import { cn } from "cn"
import { headsOf, pullKey, pullName, shortSha, sortThreads, verdictOf } from "./change"
import { useChangeReview } from "./context"
import { outlineButton, primaryButton, quietButton } from "./styles"

type Verdict = "approved" | "changes_requested"

const GAVE: Record<string, string> = { approved: "You approved this version.", changes_requested: "You requested changes on this version." }

/** Whether the page still shows the change as it is, and how to catch up when it does not */
export type Freshness = {
  /** Why what is on screen is out of date, or "" */
  stale: string
  loading: boolean
  /** Why the last attempt to load the new version failed */
  failed: Error | null
  load: () => Promise<void>
}

/**
 * The verdict, always in reach. Both buttons open a sheet with an optional
 * note, so an approval, which can merge the change, takes two taps. While the
 * page is out of date it offers the new version instead of a verdict.
 */
export function DecisionBar({ review, me, pulls, unreadable, waiting, freshness, onConflict }: {
  review: Review
  me: string | undefined
  /** The pull requests on screen, at the commits on screen */
  pulls: ReviewPull[]
  /** Those of them whose diff could not be shown */
  unreadable: Set<string>
  /** The diffs are still loading: nobody has seen the change yet */
  waiting: boolean
  freshness: Freshness
  onConflict: () => void
}) {
  const [deciding, setDeciding] = useState<Verdict | null>(null)
  const bar = useRef<HTMLDivElement>(null)
  const from = useRef<HTMLButtonElement | null>(null)
  const closed = useRef(false)
  const stood = useAimed(String(deciding))
  const close = () => {
    closed.current = true
    setDeciding(null)
  }
  const mine = verdictOf(review.rounds ?? [], me, pulls)
  const open = (verdict: Verdict) => (e: { currentTarget: HTMLButtonElement }) => {
    from.current = e.currentTarget
    closed.current = false
    setDeciding(verdict)
  }

  return (
    <div
      ref={bar}
      role="region"
      aria-label="Your verdict"
      tabIndex={-1}
      className="sticky bottom-0 z-30 -mx-5 mt-auto border-t bg-surface px-5 pt-3 pb-[max(--spacing(3),env(safe-area-inset-bottom))] text-sm outline-none lg:-mx-page lg:px-page"
    >
      {freshness.stale ? (
        <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
          <p className="flex-1">{freshness.stale}</p>
          <LoadNew freshness={freshness} />
        </div>
      ) : (
        <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
          <p className={cn("flex-1", !waiting && !mine && "max-sm:hidden")}>{waiting ? "Loading the changes." : mine ? GAVE[mine] : ""}</p>
          <div className="flex gap-2">
            <Button variant="outline" className={cn(outlineButton, "flex-1 sm:flex-none")} disabled={waiting} onClick={open("changes_requested")}>
              Request changes
            </Button>
            <Button className={cn(primaryButton, "flex-1 sm:flex-none")} disabled={waiting} onClick={open("approved")}>
              Approve
            </Button>
          </div>
        </div>
      )}
      <Sheet open={deciding !== null} onOpenChange={(next) => !next && close()}>
        <SheetContent
          side="bottom"
          showCloseButton={false}
          // The sheet itself takes focus: a stray Enter sends nothing, and a phone's keyboard stays down
          onOpenAutoFocus={(e) => {
            e.preventDefault()
            ;(e.currentTarget as HTMLElement).focus()
          }}
          // The second half of a double click lands beside the sheet on a wide screen
          onInteractOutside={(e) => {
            if (!stood()) e.preventDefault()
          }}
          onCloseAutoFocus={(e) => {
            e.preventDefault()
            ;(from.current?.isConnected ? from.current : bar.current)?.focus()
          }}
          className="mx-auto max-h-[90dvh] max-w-160 overflow-y-auto rounded-t-card px-5 pt-5 outline-none"
        >
          {deciding ? (
            <ClosedByReader value={closed}>
              <DecisionForm verdict={deciding} review={review} pulls={pulls} unreadable={unreadable} freshness={freshness} onConflict={onConflict} onClose={close} />
            </ClosedByReader>
          ) : null}
        </SheetContent>
      </Sheet>
    </div>
  )
}

function LoadNew({ freshness, onLoaded }: { freshness: Freshness; onLoaded?: () => void }) {
  return (
    <div className="flex flex-col gap-2">
      {freshness.failed ? <Refusal error={freshness.failed} /> : null}
      <Button type="button" className={primaryButton} disabled={freshness.loading} onClick={() => void freshness.load().then(onLoaded)}>
        {freshness.loading ? "Loading" : "Load the new version"}
      </Button>
    </div>
  )
}

function whatFollows(verdict: Verdict, mode: string | undefined): string {
  if (verdict === "changes_requested") return mode === "enforce" ? "The change cannot merge until this is settled." : "Your verdict is recorded. It does not block merging."
  return mode === "enforce" ? "The change then merges by itself once its checks pass." : "Your verdict is recorded. It merges nothing."
}

function DecisionForm({ verdict, review, pulls, unreadable, freshness, onConflict, onClose }: {
  verdict: Verdict
  review: Review
  pulls: ReviewPull[]
  unreadable: Set<string>
  freshness: Freshness
  onConflict: () => void
  onClose: () => void
}) {
  const { id, drafts, setDrafts, announce } = useChangeReview()
  const submit = useSubmitRound(id)
  const approving = verdict === "approved"
  const { blocking, questions } = sortThreads(review.threads ?? [])
  const settles = approving ? blocking : []
  // The bar's button and this one stand in the same place, and an approval can merge the change
  const aimed = useAimed(verdict, !freshness.stale)

  const send = () => {
    if (freshness.stale || !aimed()) return
    const note = drafts.note.trim()
    void submit
      .send(approving ? "Approve this change" : "Request changes", {
        verdict,
        overall_note: note,
        heads: headsOf(pulls),
        ...(settles.length ? { resolve: settles.map((t) => t.id ?? 0) } : {}),
      })
      .then((result) => {
        if (result === "moved") onConflict()
        if (result !== "sent") return
        setDrafts((d) => (d.note.trim() === note ? { ...d, note: "" } : d))
        announce(GAVE[verdict])
        onClose()
      })
  }

  return (
    <form
      aria-label={approving ? "Approve" : "Request changes"}
      className="flex flex-col gap-4"
      onSubmit={(e) => {
        e.preventDefault()
        send()
      }}
    >
      <div className="flex flex-col gap-1">
        <SheetTitle className="text-lg">{approving ? "Approve this change" : "Request changes"}</SheetTitle>
        <SheetDescription>{whatFollows(verdict, review.gate?.mode)}</SheetDescription>
      </div>
      <Covered pulls={pulls} unreadable={unreadable} />
      {settles.length ? (
        <div className="flex flex-col gap-2 rounded-lg border border-l-4 border-l-(--color-accent-warn) p-3">
          <p className="font-medium">{settles.length === 1 ? "This settles 1 open request for a change:" : `This settles ${settles.length} open requests for a change:`}</p>
          <ul className="flex flex-col gap-2">
            {settles.map((t) => (
              <OpenRequest key={t.id} thread={t} />
            ))}
          </ul>
        </div>
      ) : null}
      {approving && questions.length ? <p>{questions.length === 1 ? "1 question is still open." : `${questions.length} questions are still open.`}</p> : null}
      {!approving && !blocking.length && !drafts.note.trim() ? <p>No line has a request yet. Say below what must change, or close this and tap a line.</p> : null}
      {drafts.comment.trim() ? <p>You have an unsent comment{drafts.target ? ` on line ${drafts.target.line} of ${drafts.target.path}` : ""}. It is not part of this.</p> : null}
      <div className="flex flex-col gap-2">
        <Label htmlFor="verdict-note">Note (optional)</Label>
        <Textarea id="verdict-note" className="min-h-24" value={drafts.note} onChange={(e) => setDrafts((d) => ({ ...d, note: e.target.value }))} />
      </div>
      {freshness.stale ? (
        <div role="alert" className="flex flex-col gap-3 rounded-lg border p-3">
          <p>
            {freshness.stale} Nothing was sent{drafts.note.trim() ? ", and your note is kept" : ""}.
          </p>
          <LoadNew freshness={freshness} onLoaded={onClose} />
        </div>
      ) : submit.failed ? (
        <Refusal error={submit.failed} />
      ) : null}
      <div className="sticky bottom-0 -mx-5 flex justify-end gap-2 bg-popover px-5 pt-3 pb-[max(--spacing(5),env(safe-area-inset-bottom))]">
        <Button type="button" variant="ghost" className={quietButton} onClick={onClose}>
          Close
        </Button>
        {freshness.stale ? null : (
          <Button type="submit" className={primaryButton} disabled={submit.busy}>
            {submit.busy ? "Sending" : approving ? (settles.length ? `Settle ${settles.length} and approve` : "Approve") : "Request changes"}
          </Button>
        )}
      </div>
    </form>
  )
}

/** The exact commits the verdict names */
function Covered({ pulls, unreadable }: { pulls: ReviewPull[]; unreadable: Set<string> }): ReactNode {
  return (
    <ul className="flex flex-col gap-1">
      {pulls.map((p) => (
        <li key={pullKey(p)}>
          {pullName(p)} at commit <span className="font-mono text-xs">{shortSha(p.head_sha)}</span>
          {p.draft ? ", a draft" : ""}
          {unreadable.has(pullKey(p)) ? <span className="block font-medium">Its diff could not be shown here. Read this commit on GitHub first.</span> : null}
        </li>
      ))}
    </ul>
  )
}

function OpenRequest({ thread }: { thread: ReviewThread }) {
  return (
    <li>
      <span className="block font-mono text-xs [overflow-wrap:anywhere]">
        {thread.anchor?.path}:{thread.anchor?.line}
      </span>
      <span className="line-clamp-2">{thread.messages?.[0]?.body?.split("\n\n")[0].replace(/`|\*\*/g, "")}</span>
    </li>
  )
}
