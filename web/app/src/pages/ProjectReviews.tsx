import { useParams } from "@tanstack/react-router"
import { type Approval, useApprovals } from "@/api/approvals"
import type { Review } from "@/api/queries"
import { useProjectReviews } from "@/api/reviews"
import { ApprovalRow } from "@/components/approval/ApprovalRow"
import { ReviewRow } from "@/components/review/ReviewRow"
import { KeepFocus } from "@/components/view/keep-focus"
import { Disclosure, Empty, Page, QueryPart, Section } from "@/components/view/page"
import { RowList } from "@/components/view/row-list"

/** A project's Reviews: the decisions its work waits for, and the reviews opened on it */
export function ProjectReviews() {
  const { projectId } = useParams({ from: "/projects/$projectId/reviews" })
  const approvals = useApprovals({ project: projectId })
  const reviews = useProjectReviews(projectId)
  return (
    <Page title="Reviews">
      <Section title="Waiting for a decision" count={approvals.data?.length || undefined}>
        <QueryPart query={approvals} noun="the approvals">
          {(rows) => (rows.length === 0 ? <Empty>Nothing in this project waits for a decision.</Empty> : <Waiting rows={rows} loading={approvals.isFetching} />)}
        </QueryPart>
      </Section>
      <QueryPart query={reviews} noun="the reviews">
        {(rows) => <ReviewLists rows={rows} projectId={projectId} />}
      </QueryPart>
    </Page>
  )
}

/** The viewer's own first; otherwise as the server orders them, the ones asked for first first */
function Waiting({ rows, loading }: { rows: Approval[]; loading: boolean }) {
  const mine = rows.filter((row) => row.waiting_on === "you")
  const rest = rows.filter((row) => row.waiting_on !== "you")
  return (
    <KeepFocus present={rows.map((row) => row.id)}>
      {(leaving) => (
        <RowList label="Waiting for a decision">
          {[...mine, ...rest].map((row) => (
            <ApprovalRow key={row.id} approval={row} inProject loading={loading} onDecided={() => leaving(row.id)} />
          ))}
        </RowList>
      )}
    </KeepFocus>
  )
}

function ReviewLists({ rows, projectId }: { rows: Review[]; projectId: string }) {
  const open = rows.filter((review) => !review.closed_at)
  // The one that closed last is the one people look for
  const closed = rows.filter((review) => review.closed_at).sort((a, b) => Date.parse(b.closed_at ?? "") - Date.parse(a.closed_at ?? ""))
  const list = (label: string, reviews: Review[]) => (
    <RowList label={label}>
      {reviews.map((review) => (
        <ReviewRow key={review.id} review={review} projectId={projectId} />
      ))}
    </RowList>
  )
  return (
    <>
      <Section title="Open reviews" count={open.length || undefined}>
        {open.length === 0 ? <Empty>No open reviews.</Empty> : list("Open reviews", open)}
      </Section>
      {closed.length > 0 ? (
        <Disclosure title="Closed reviews" count={closed.length}>
          {list("Closed reviews", closed)}
        </Disclosure>
      ) : null}
    </>
  )
}
