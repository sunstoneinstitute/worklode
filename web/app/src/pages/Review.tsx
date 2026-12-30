import { useParams } from "@tanstack/react-router"
import { HttpError, useReview, useReviewGuide } from "@/api/queries"
import type { Review as ReviewData } from "@/api/queries"
import { ThreadItem } from "@/editor/CommentPanel"
import { AppLink } from "@/components/view/app-link"
import { Main } from "@/components/view/main"
import { People } from "@/components/view/names"
import { QueryPage } from "@/components/view/page"
import { usePageTitle } from "@/hooks/use-page-title"
import { ChangeReview } from "@/review/ChangeReview"
import { Guide } from "@/review/Guide"

/**
 * A review (WL-REQ-1775). A change, which is a task's pull requests or one
 * pull request, gets the page that decides whether it may merge
 * (src/review/ChangeReview.tsx).
 */
export function Review() {
  const { reviewId } = useParams({ from: "/projects/$projectId/reviews/$reviewId" })
  const review = useReview(reviewId)
  if (!review.data && review.error instanceof HttpError && review.error.status === 403) {
    return (
      <Main className="p-5 pt-8 lg:p-page">
        <p role="alert" className="rounded-card bg-surface p-5 text-sm">
          You may not read this review. The server said: {review.error.message}
        </p>
      </Main>
    )
  }
  return (
    <QueryPage query={review} noun="this review">
      {(data) =>
        data.task || data.pr_number ? (
          <ChangeReview key={reviewId} id={reviewId} review={data} refetch={async () => (await review.refetch({ throwOnError: true })).data!} />
        ) : (
          <ReviewBody review={data} id={reviewId} />
        )
      }
    </QueryPage>
  )
}

/**
 * A document or rule review, read-only: its subject, reviewers, each round's
 * verdict, the guide and every thread. These are written through `lode review`,
 * so the page has no form. An `obsolete` thread is listed struck through, never
 * hidden (WL-REQ-1317).
 */
function ReviewBody({ review, id }: { review: ReviewData; id: string }) {
  usePageTitle(`Review ${review.id}: ${review.subject_title ?? ""}`)
  const rounds = review.rounds ?? []
  const threads = review.threads ?? []
  const focused = rounds.at(-1)?.focused ?? false
  const guide = useReviewGuide(id, focused)
  return (
    <Main className="flex flex-col gap-6 p-5 pt-8 text-sm lg:p-page">
      <header className="flex flex-col gap-1">
        <h1 className="text-22 font-medium wrap-anywhere">
          Review {review.id}: {review.subject_title || review.task || `${review.subject} ${review.doc || review.rule || ""}`}
        </h1>
        <p className="wrap-anywhere">
          {review.subject_ref ? (
            <>
              Of <AppLink href={review.subject_url ?? ""}>{review.subject_ref}</AppLink>,{" "}
            </>
          ) : null}
          {(review.state ?? "").replaceAll("_", " ")}, opened by {review.opened_by_name || review.opened_by} {review.opened_at?.slice(0, 10)}. Reviewers:{" "}
          {(review.reviewer_names ?? review.reviewers ?? []).join(", ") || "none"}.
        </p>
        {review.reason ? <p>{review.reason}</p> : null}
      </header>
      <section aria-label="Rounds" className="flex flex-col gap-2">
        <h2 className="font-medium">Rounds</h2>
        {rounds.length === 0 ? <p>No rounds yet.</p> : null}
        <ul className="flex flex-col gap-1">
          {rounds.map((r) => (
            <li key={r.round}>
              Round {r.round}: {(r.verdict ?? "").replaceAll("_", " ")} by <People ids={[r.actor]} />{r.focused ? " (focused)" : ""}
              {r.overall_note ? `. ${r.overall_note}` : ""}
            </li>
          ))}
        </ul>
      </section>
      {guide.data ? <Guide guide={guide.data} /> : null}
      <section aria-label="Threads" className="flex flex-col gap-3">
        <h2 className="font-medium">Threads</h2>
        {threads.length === 0 ? <p>No threads.</p> : null}
        <ul className="flex flex-col gap-3">
          {threads.map((t) => (
            <ThreadItem key={t.id} thread={t} readOnly />
          ))}
        </ul>
      </section>
    </Main>
  )
}
