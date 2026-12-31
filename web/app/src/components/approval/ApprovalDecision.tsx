import { useId, useState } from "react"
import { cn } from "cn"
import { toast } from "sonner"
import { type Approval, type Verdict, isDecidedAs, useDecideApproval } from "@/api/approvals"
import { HttpError, isUnanswered } from "@/api/queries"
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
 * elsewhere, so it is what stood when this page had loaded (`useAsRead`).
 * `follow` takes what stands now: while the page still loads, and always on one
 * that shows the text itself. An earlier decision is on the page beside the
 * buttons, so the one it replaces is what stood when its form opened.
 */
export function ApprovalDecision({ approval, atEnd, follow = false, onDecided }: { approval: Approval; atEnd?: boolean; follow?: boolean; onDecided?: () => void }) {
  const decide = useDecideApproval()
  const [read, takeNewest] = useAsRead(approval, follow)
  const [asking, setAsking] = useState<Act | null>(null)
  /** The decision that stood when the form opened; none after a refusal that said what stands now */
  const [stood, setStood] = useState<string>()
  /** What was sent, when nobody knows whether it was recorded */
  const [lost, setLost] = useState<{ approval: Approval; verdict: Verdict; note?: string }>()
  // Cancelling the form puts focus back on the button that opened it
  const [cancelled, setCancelled] = useState<Verdict>()
  const reasonId = useId()

  if (!approval.subject_revision) return <p className="text-text-primary/75">No version has been chosen for review yet.</p>

  const what = subjectName(approval)
  const refused = approval.decide?.allowed === false ? asSentence(approval.decide.reason ?? "you cannot decide this approval") : undefined
  const acts = approval.review_kind === "impact" ? IMPACT : REVIEW
  const note = cn("text-13 text-text-primary/75", atEnd && "text-balance sm:max-w-80")

  function ask(act: Act | null) {
    setAsking(act)
    setLost(undefined)
    setStood(act ? approval.decision_sha256 : undefined)
  }

  // The page shows by now that it was: there is nothing left to send
  if (lost && isDecidedAs(approval, lost.approval, lost.verdict, lost.note)) ask(null)

  async function send(act: Act, note?: string) {
    const { subject_revision, text_sha256 } = read
    try {
      await decide.mutateAsync({ approval: { ...approval, subject_revision, text_sha256, decision_sha256: stood ?? approval.decision_sha256 }, verdict: act.verdict, note })
    } catch (error) {
      if (error instanceof HttpError && error.changed) {
        takeNewest()
        setStood(undefined)
      }
      if (isUnanswered(error)) setLost({ approval, verdict: act.verdict, note })
      throw error
    }
    toast.success(`${act.done} ${what}`)
    onDecided?.()
  }

  if (asking) {
    return (
      <ReasonForm
        label={asking.ask ?? ""}
        submit={asking.label}
        act={`${asking.label}: ${what}`}
        autoFocus
        onSubmit={async (note) => {
          await send(asking, note)
          ask(null)
        }}
        onCancel={() => {
          setCancelled(asking.verdict)
          ask(null)
        }}
      />
    )
  }
  return (
    <div className={cn("flex flex-col gap-1.5", atEnd && "sm:items-end sm:text-right")}>
      <div role="group" aria-label={`Decide ${what}`} className={cn("flex flex-wrap items-center gap-2", atEnd && "sm:justify-end")}>
        {acts.map((act) =>
          act.ask && !refused ? (
            <Button key={act.verdict} type="button" variant="outline" autoFocus={cancelled === act.verdict} onClick={() => ask(act)}>
              {act.label}
            </Button>
          ) : (
            <TwoStepButton
              key={act.verdict}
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
