import { useRef, useState } from "react"
import { useNavigate } from "@tanstack/react-router"
import { toast } from "sonner"
import { type Approval, useWithdrawApproval } from "@/api/approvals"
import { Button } from "@/components/ui/button"
import { Section } from "@/components/view/page"
import { type FreeFocus, watchFocus } from "@/lib/focus"
import { asSentence } from "@/lib/sentence"
import { ReasonForm } from "./ReasonForm"
import { isUnnamed } from "./words"

/**
 * Takes back a sign-off that somebody asked for by hand (WL-REQ-1607), in two
 * steps, with a reason. The server names it on the approval (`withdraw`) only
 * where it can be taken back; someone who may not reads who can.
 */
export function WithdrawSignOff({ approval, onWithdrawn }: { approval: Approval; onWithdrawn?: (free: FreeFocus) => unknown }) {
  const free = useRef<FreeFocus>(() => true)
  const withdraw = useWithdrawApproval(() => {
    toast.success(`Withdrew the sign-off ${approval.lane && !isUnnamed(approval) ? `“${approval.lane}” ` : ""}of ${approval.title || approval.entity_ref}`)
    return onWithdrawn?.(free.current)
  })
  const [step, setStep] = useState<"idle" | "asking" | "cancelled">("idle")

  if (!approval.withdraw) return null
  if (!approval.withdraw.allowed) return <p className="text-text-primary/75">{asSentence(approval.withdraw.reason ?? "you cannot withdraw this sign-off")}</p>
  if (step === "asking") {
    return (
      <ReasonForm
        label="Why is this sign-off no longer needed?"
        submit="Withdraw it"
        autoFocus
        onSubmit={(reason) => {
          free.current = watchFocus()
          return withdraw.mutateAsync({ id: approval.id ?? 0, reason })
        }}
        onCancel={() => setStep("cancelled")}
      />
    )
  }
  return (
    // Cancelling puts the focus back where it came from
    <Button type="button" variant="outline" autoFocus={step === "cancelled"} onClick={() => setStep("asking")}>
      Withdraw this sign-off
    </Button>
  )
}

/** The same on an approval's own page, which is gone once it is withdrawn */
export function ApprovalWithdrawal({ approval }: { approval: Approval }) {
  const navigate = useNavigate()
  if (!approval.withdraw) return null
  const leave = () =>
    approval.entity_kind === "deliverable" && approval.project
      ? navigate({ to: "/projects/$projectId/deliverables", params: { projectId: approval.project } })
      : navigate({ to: "/reviews" })
  return (
    <Section title="Added by hand" className="items-start">
      <p className="max-w-prose">
        Somebody asked for this sign-off beside the ones the review flow asks for. Once it is withdrawn, nothing waits for it any more, and later versions do not
        ask for it again.
      </p>
      <WithdrawSignOff approval={approval} onWithdrawn={leave} />
    </Section>
  )
}
