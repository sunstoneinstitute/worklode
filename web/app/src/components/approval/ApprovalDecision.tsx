import { useId, useRef, useState } from "react"
import { cn } from "cn"
import { toast } from "sonner"
import { type Approval, type Verdict, useDecideApproval } from "@/api/approvals"
import { Button } from "@/components/ui/button"
import { TwoStepButton } from "@/components/view/two-step-button"
import { useSeenVersion } from "@/hooks/use-seen-version"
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
 * An open approval can move on to a newer version while it is on screen; then
 * deciding waits until the viewer says they read that one.
 * In a row it sits at the right (`atEnd`); in the text of a page it does not.
 */
export function ApprovalDecision({ approval, atEnd, onDecided }: { approval: Approval; atEnd?: boolean; onDecided?: () => void }) {
  const decide = useDecideApproval()
  const [asking, setAsking] = useState<Act | null>(null)
  // Cancelling the form puts focus back on the button that opened it
  const [cancelled, setCancelled] = useState<Verdict>()
  const reasonId = useId()
  const box = useRef<HTMLDivElement>(null)
  const { changed, markSeen } = useSeenVersion(approval.subject_revision ?? "")

  if (!approval.subject_revision) return <p className="text-text-primary/75">No version has been chosen for review yet.</p>

  const what = subjectName(approval)
  const refused = approval.decide?.allowed === false ? asSentence(approval.decide.reason ?? "you cannot decide this approval") : undefined
  const waits = refused ?? (changed ? "read the new version first" : undefined)
  const acts = approval.review_kind === "impact" ? IMPACT : REVIEW
  const note = cn("text-13 text-text-primary/75", atEnd && "text-balance sm:max-w-80")

  const movedOn = changed && !refused ? (
    <div role="alert" className={cn("flex flex-col items-start gap-2 rounded-card bg-secondary p-3", atEnd && "text-balance sm:max-w-80 sm:items-end sm:text-right")}>
      <p id={reasonId}>A newer version came in while you had this open. Open it and read what changed before you decide.</p>
      <Button
        type="button"
        variant="outline"
        size="sm"
        onClick={() => {
          markSeen()
          box.current?.focus()
        }}
      >
        I have read the new version
      </Button>
    </div>
  ) : null

  async function send(act: Act, note?: string) {
    if (changed) throw new Error("Read the new version first, then decide")
    await decide.mutateAsync({ approval, verdict: act.verdict, note })
    toast.success(`${act.done} ${what}`)
    onDecided?.()
  }

  if (asking) {
    return (
      <div ref={box} tabIndex={-1} className="flex flex-col gap-3 outline-none">
        {movedOn}
        <ReasonForm
          label={asking.ask ?? ""}
          submit={asking.label}
          autoFocus
          onSubmit={async (note) => {
            await send(asking, note)
            setAsking(null)
          }}
          onCancel={() => {
            setCancelled(asking.verdict)
            setAsking(null)
          }}
        />
      </div>
    )
  }
  return (
    <div ref={box} tabIndex={-1} className={cn("flex flex-col gap-1.5 outline-none", atEnd && "sm:items-end sm:text-right")}>
      {movedOn}
      <div role="group" aria-label={`Decide ${what}`} className={cn("flex flex-wrap items-center gap-2", atEnd && "sm:justify-end")}>
        {acts.map((act) =>
          act.ask && !waits ? (
            <Button key={act.verdict} type="button" variant="outline" autoFocus={cancelled === act.verdict} onClick={() => setAsking(act)}>
              {act.label}
            </Button>
          ) : (
            <TwoStepButton
              // A question about one version never turns into one about the next
              key={`${act.verdict} ${approval.subject_revision}`}
              variant={act.ask ? "outline" : "default"}
              confirm={`${act.label === "Approve" ? "Approve" : "Confirm the decision on"} ${what}`}
              disabledReason={waits}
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
