import { useId, useState } from "react"
import { cn } from "cn"
import { toast } from "sonner"
import { type Approval, type Verdict, useDecideApproval } from "@/api/approvals"
import { HttpError, whenThrough } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { TwoStepButton } from "@/components/view/two-step-button"
import { useAsRead } from "@/hooks/use-as-read"
import { asSentence } from "@/lib/sentence"
import { ReasonForm } from "./ReasonForm"
import { subjectName } from "./words"

interface Act {
  verdict: Verdict
  label: string
  /** The question its form asks; a verdict without one is confirmed in place */
  ask?: string
  done: string
}

const REVIEW: Act[] = [
  { verdict: "approve", label: "Approve", done: "Approved" },
  { verdict: "request_changes", label: "Request changes", ask: "What has to change?", done: "Asked for changes to" },
  { verdict: "reject", label: "Reject", ask: "Why is this rejected?", done: "Rejected" },
]

// An impact review asks whether an earlier approval still holds, and sending
// it back opens that review again (WL-REQ-1766)
const IMPACT: Act[] = [
  { verdict: "approve", label: "Confirm decision holds", done: "Confirmed the decision on" },
  { verdict: "request_changes", label: "Reopen", ask: "Why does the decision no longer hold?", done: "Reopened the review of" },
]

/**
 * The decision on one approval. The server says whether the viewer may take
 * it; a viewer who may not sees the buttons disabled, with its reason.
 * `onDecided` runs once the decision is in and the page is read again.
 * In a row it sits at the right (`atEnd`); in the text of a page it does not.
 *
 * The decision is about the version and the text its reader saw. They read it
 * elsewhere, so it is what stood when this page had loaded (`useAsRead`). When
 * that has moved on the server refuses, and says what changed.
 * `follow` takes what stands now: while the page still loads, and always on one
 * that shows the text itself. An earlier decision is on the page beside the
 * buttons, so the one it replaces is what stood when its form opened.
 *
 * The answer to an impact review judges its note, which the page shows. It goes
 * with the note that stood there first, also when another came in since. One
 * that the viewer wrote here (`ownNote`) they have read.
 */
export function ApprovalDecision({
  approval,
  atEnd,
  follow = false,
  ownNote,
  onDecided,
}: {
  approval: Approval
  atEnd?: boolean
  follow?: boolean
  ownNote?: string
  onDecided?: () => void
}) {
  const decide = useDecideApproval()
  // Until there is a version nobody has read one, and the first is what they read
  const [read, takeNewest] = useAsRead(approval, follow || !approval.subject_revision)
  // Nobody can answer before there is a note, so the first one is what they read
  const [noteRead, takeNewestNote] = useAsRead(approval.note_sha256, follow || !approval.note)
  const note_sha256 = approval.note && approval.note === ownNote ? approval.note_sha256 : noteRead
  /** The act whose form is open, and the decision that stood when it opened; none after a refusal that said what stands now */
  const [asking, setAsking] = useState<{ act: Act; stood?: string } | null>(null)
  const decision_sha256 = asking?.stood ?? approval.decision_sha256
  // Cancelling the form puts focus back on the button that opened it
  const [cancelled, setCancelled] = useState<Verdict>()
  const reasonId = useId()

  if (!approval.subject_revision) return <p className="text-text-primary/75">No version has been chosen for review yet.</p>

  // The question names what the decision is sent for, also when the row shows a newer one by now
  const what = subjectName(read)
  const refused = approval.decide?.allowed === false ? asSentence(approval.decide.reason ?? "you cannot decide this approval") : undefined
  const acts = approval.review_kind === "impact" ? IMPACT : REVIEW
  const note = cn("text-13 text-text-primary/75", atEnd && "text-balance sm:max-w-80")

  async function send(act: Act, note?: string) {
    const { subject_revision, text_sha256 } = read
    try {
      await whenThrough(decide.mutateAsync({ approval: { ...approval, subject_revision, text_sha256, note_sha256, decision_sha256 }, verdict: act.verdict, note }), () => {
        toast.success(`${act.done} ${what}`)
        setAsking((now) => (now?.act === act ? null : now))
      })
    } catch (error) {
      if (error instanceof HttpError && error.changed) {
        takeNewest()
        takeNewestNote()
        setAsking((now) => now && { act: now.act })
      }
      throw error
    }
    onDecided?.()
  }

  if (asking) {
    return (
      <ReasonForm
        label={asking.act.ask ?? ""}
        submit={asking.act.label}
        act={`${asking.act.label}: ${what}`}
        autoFocus
        onSubmit={(note) => send(asking.act, note)}
        onCancel={() => {
          setCancelled(asking.act.verdict)
          setAsking(null)
        }}
      />
    )
  }
  return (
    <div className={cn("flex flex-col gap-1.5", atEnd && "sm:items-end sm:text-right")}>
      <div role="group" aria-label={`Decide ${what}`} className={cn("flex flex-wrap items-center gap-2", atEnd && "sm:justify-end")}>
        {acts.map((act) =>
          act.ask && !refused ? (
            <Button key={act.verdict} type="button" variant="outline" autoFocus={cancelled === act.verdict} onClick={() => setAsking({ act, stood: approval.decision_sha256 })}>
              {act.label}
            </Button>
          ) : (
            <TwoStepButton
              key={act.verdict}
              subject={`${read.subject_revision} ${note_sha256 ?? ""} ${decision_sha256 ?? ""}`}
              variant={act.ask ? "outline" : "default"}
              confirm={`${act.label === "Approve" ? "Approve" : "Confirm the decision on"} ${what}`}
              disabledReason={refused}
              reasonId={reasonId}
              onConfirm={() => send(act)}
            >
              {act.label}
            </TwoStepButton>
          ),
        )}
      </div>
      {refused ? (
        <p id={reasonId} className={note}>
          {refused}
        </p>
      ) : null}
      {approval.decide?.self_review ? (
        <p className={note}>This is your own work. Your decision is recorded as a self-review.</p>
      ) : null}
    </div>
  )
}
