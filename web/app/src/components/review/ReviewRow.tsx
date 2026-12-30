import type { Review } from "@/api/queries"
import { AppLink } from "@/components/view/app-link"
import { StateChip } from "@/components/view/chip"
import { Fact } from "@/components/view/page"
import { Row } from "@/components/view/row-list"
import { Time } from "@/components/view/time"

// What each kind of review reads (WL-REQ-1322)
const SUBJECTS: Record<string, string> = { change: "change for task", doc: "document", rule: "rule" }

/** One review in a list: what it reads, where it stands and who is on it. The title opens the review. */
export function ReviewRow({ review, projectId }: { review: Review; projectId: string }) {
  return (
    <Row side={<StateChip state={review.state ?? ""} />}>
      <p>
        <AppLink href={`/projects/${projectId}/reviews/${review.id}`} className="font-medium wrap-anywhere">
          {review.subject_title || review.subject_ref || `Review ${review.id}`}
        </AppLink>
      </p>
      <p className="flex flex-wrap gap-x-4 gap-y-1 text-13 wrap-anywhere text-text-primary/75">
        <span>
          {review.pr_number ? "pull request" : (SUBJECTS[review.subject ?? ""] ?? review.subject)} {review.subject_url ? <AppLink href={review.subject_url}>{review.subject_ref}</AppLink> : review.subject_ref}
        </span>
        <Fact label="Reviewers">{(review.reviewer_names ?? review.reviewers ?? []).join(", ") || "none"}</Fact>
        {review.round ? <Fact label="Round">{review.round}</Fact> : null}
        <Fact label="Opened">
          by {review.opened_by_name || review.opened_by} <Time value={review.opened_at} age />
        </Fact>
        {review.closed_at ? (
          <Fact label="Closed">
            <Time value={review.closed_at} age />
          </Fact>
        ) : null}
      </p>
    </Row>
  )
}
