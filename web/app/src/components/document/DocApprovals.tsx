import type { DocPage } from "@/api/docs"
import { AppLink } from "@/components/view/app-link"
import { Fact } from "@/components/view/page"
import { Time } from "@/components/view/time"

/** A document's approvals that await a decision (WL-REQ-1928) */
export function DocApprovals({ approvals }: { approvals: NonNullable<DocPage["approvals"]> }) {
  return (
    <ul aria-label="Approvals" className="flex flex-col gap-4">
      {approvals.map((approval) => (
        <li key={approval.id} className="flex flex-col gap-2 rounded-card border border-divider-line/40 p-4">
          <p className="wrap-anywhere">
            <AppLink href={`/approvals/${approval.id}`} className="font-medium">
              Approval {approval.id}
            </AppLink>{" "}
            of {[approval.title, approval.subject_revision ? `version ${approval.subject_revision}` : ""].filter(Boolean).join(", ")}
          </p>
          <p className="flex flex-wrap gap-x-5 gap-y-1.5 text-text-primary/75">
            {approval.task ? (
              <Fact label="Task">
                <AppLink href={`/tasks/${approval.task}`}>{approval.task}</AppLink>
              </Fact>
            ) : null}
            <Fact label="Lane">{approval.lane}</Fact>
            <Fact label="Waiting for">{approval.required_actor_name}</Fact>
            <Fact label="Asked">
              <Time value={approval.created_at} age />
            </Fact>
          </p>
          {approval.subject_revision ? (
            <p>
              Decide it in the <AppLink href="/reviews">Reviews</AppLink> queue.
            </p>
          ) : (
            <p className="text-text-primary/75">No version has been chosen for review yet.</p>
          )}
        </li>
      ))}
    </ul>
  )
}
