import type { Approval } from "@/api/approvals"
import { Fact } from "@/components/view/page"
import { hasLane, isUnnamed } from "./words"

/** Which of a version's sign-offs an approval is, nothing where the rest of the row says so */
export function Lane({ approval }: { approval: Approval }) {
  if (isUnnamed(approval)) return <span>Added by hand</span>
  if (!hasLane(approval)) return null
  return (
    <Fact label="Lane">
      <span className="font-mono wrap-anywhere">{approval.lane}</span>
    </Fact>
  )
}
