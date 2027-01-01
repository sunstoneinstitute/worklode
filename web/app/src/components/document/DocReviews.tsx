import type { DocPage } from "@/api/docs"
import { AppLink } from "@/components/view/app-link"
import { Chip, StateChip } from "@/components/view/chip"
import { People } from "@/components/view/names"
import { Time } from "@/components/view/time"

type Review = NonNullable<DocPage["reviews"]>[number]

/** What an answer that is no approval, or that came with a note, did to the version it is about */
const DID: Record<string, string> = { approved: "approved", changes_requested: "asked for changes to", rejected: "rejected" }

/** How each of a document's reviewers stands, and below that what they and others wrote (WL-REQ-170) */
export function DocReviews({ reviews }: { reviews: Review[] }) {
  const assigned = reviews.filter(({ reviewer }) => reviewer)
  const answers = reviews.filter(({ state = "", note }) => state === "changes_requested" || state === "rejected" || (state === "approved" && note))
  return (
    <>
      {assigned.length > 0 ? (
        <ul aria-label="Reviewers" className="flex flex-wrap items-center gap-x-5 gap-y-2">
          <li aria-hidden="true" className="text-text-primary/60">
            Reviewers
          </li>
          {assigned.map((review) => (
            <li key={review.reviewer} className="flex min-w-0 items-center gap-2">
              <People ids={[review.reviewer]} /> <Standing review={review} />
            </li>
          ))}
        </ul>
      ) : null}
      {answers.length > 0 ? (
        <ul aria-label="What reviewers answered" className="flex flex-col gap-4">
          {answers.map(({ approval, by, state = "", version, at, note }) => (
            <li key={approval} className="flex min-w-0 flex-col gap-1.5">
              <p className="wrap-anywhere">
                {by ? <People ids={[by]} /> : "Somebody"} {DID[state]}{" "}
                <AppLink href={`/approvals/${approval}`}>version {version}</AppLink> <Time value={at} age />
              </p>
              {note ? <blockquote className="max-w-prose border-l-2 border-divider-line/40 pl-3 wrap-anywhere whitespace-pre-wrap">{note}</blockquote> : null}
            </li>
          ))}
        </ul>
      ) : null}
    </>
  )
}

/** An answer to an older version does not count for the one on the page, so it says which it was for */
function Standing({ review: { state, older, version } }: { review: Review }) {
  if (!state) return <Chip>not asked yet</Chip>
  return older ? <Chip>{`${state.replaceAll("_", " ")} on version ${version}`}</Chip> : <StateChip state={state} />
}
