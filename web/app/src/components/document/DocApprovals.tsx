import type { Approval } from "@/api/approvals"
import { ApprovalDecision } from "@/components/approval/ApprovalDecision"
import { Lane } from "@/components/approval/Lane"
import { subjectName, waitsFor } from "@/components/approval/words"
import { AppLink } from "@/components/view/app-link"
import { Fact } from "@/components/view/page"
import { Time } from "@/components/view/time"

/** A document's approvals that await a decision, each decided where the document is read (WL-REQ-1928) */
export function DocApprovals({ approvals }: { approvals: Approval[] }) {
  return (
    <ul aria-label="Approvals" className="flex flex-col gap-4">
      {approvals.map((approval) => (
        <li key={approval.id} className="flex flex-col gap-2 rounded-card border border-divider-line/40 p-4">
          <p className="wrap-anywhere">
            <AppLink href={`/approvals/${approval.id}`} className="font-medium">
              Approval {approval.id}
            </AppLink>{" "}
            of {subjectName(approval)}
          </p>
          <p className="flex flex-wrap gap-x-5 gap-y-1.5 text-text-primary/75">
            {approval.task ? (
              <Fact label="Task">
                <AppLink href={`/tasks/${approval.task}`}>{approval.task}</AppLink>
              </Fact>
            ) : null}
            <Lane approval={approval} />
            <Fact label="Waiting for">{waitsFor(approval)}</Fact>
            <Fact label="Asked">
              <Time value={approval.created_at} age />
            </Fact>
          </p>
          <ApprovalDecision approval={approval} follow />
        </li>
      ))}
    </ul>
  )
}
