import { useEffect, useRef, useState } from "react"
import { type Approval, useApprovals } from "@/api/approvals"
import { ApprovalRow } from "@/components/approval/ApprovalRow"
import { Empty, Page, QueryPart, Section } from "@/components/view/page"
import { RowList } from "@/components/view/row-list"

const GROUPS = [
  { title: "Waiting on you", holds: (row: Approval) => row.waiting_on === "you" },
  { title: "Assigned to nobody", holds: (row: Approval) => row.waiting_on === "nobody" },
  { title: "Assigned to someone else", holds: (row: Approval) => row.waiting_on !== "you" && row.waiting_on !== "nobody" },
]

/** Every approval that waits for a decision, in three groups, oldest first (WL-REQ-1765) */
export function Reviews() {
  const approvals = useApprovals()
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Page title="Reviews">
        <QueryPart query={approvals} noun="the approvals">
          {(rows) => (rows.length === 0 ? <Empty>No approvals are waiting.</Empty> : <Queue rows={rows} />)}
        </QueryPart>
      </Page>
    </div>
  )
}

function Queue({ rows }: { rows: Approval[] }) {
  const queue = useRef<HTMLDivElement>(null)
  // A decided row leaves the page with the focus in it: the queue takes it over
  const [decided, setDecided] = useState<number>()
  const refocusedFor = useRef<number>(undefined)
  useEffect(() => {
    if (decided === refocusedFor.current || rows.some((row) => row.id === decided)) return
    refocusedFor.current = decided
    queue.current?.focus()
  }, [rows, decided])
  return (
    <div ref={queue} tabIndex={-1} className="flex min-w-0 flex-col gap-8 outline-none">
      {GROUPS.map(({ title, holds }) => {
        const group = rows.filter(holds)
        if (group.length === 0) return null
        return (
          <Section key={title} title={title} count={group.length}>
            <RowList label={title}>
              {group.map((row) => (
                <ApprovalRow key={row.id} approval={row} onDecided={() => setDecided(row.id)} />
              ))}
            </RowList>
          </Section>
        )
      })}
    </div>
  )
}
