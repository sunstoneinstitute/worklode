import { useProjectReviews } from "@/api/reviews"
import { Empty, QueryPart, Section } from "@/components/view/page"
import { RowList } from "@/components/view/row-list"
import { ReviewRow } from "./ReviewRow"

/** A project's reviews that are not closed yet, for a page about something else */
export function OpenReviews({ projectId }: { projectId: string }) {
  const reviews = useProjectReviews(projectId, true)
  return (
    <Section title="Open reviews" count={reviews.data?.length || undefined}>
      <QueryPart query={reviews} noun="the reviews">
        {(rows) =>
          rows.length === 0 ? (
            <Empty>No open reviews.</Empty>
          ) : (
            <RowList label="Open reviews">
              {rows.map((review) => (
                <ReviewRow key={review.id} review={review} projectId={projectId} />
              ))}
            </RowList>
          )
        }
      </QueryPart>
    </Section>
  )
}
