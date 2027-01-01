import { useParams } from "@tanstack/react-router"
import { type ApprovalDetail, type ApprovalHistoryEntry, useApproval, useNoteApproval } from "@/api/approvals"
import { ApprovalDecision } from "@/components/approval/ApprovalDecision"
import { EntityLink } from "@/components/approval/ApprovalRow"
import { ReasonForm } from "@/components/approval/ReasonForm"
import { SubjectVersion, Version } from "@/components/approval/Version"
import { hasLane, isMoment, kindName, sourceName, waitsFor } from "@/components/approval/words"
import { asSentence } from "@/lib/sentence"
import { AppLink } from "@/components/view/app-link"
import { Chip, StateChip } from "@/components/view/chip"
import { Empty, Fact, Page, QueryPage, Section } from "@/components/view/page"
import { RowList } from "@/components/view/row-list"
import { Time } from "@/components/view/time"

type Reference = NonNullable<ApprovalDetail["governed"]>[number]

/** One approval: what it governs, who decided and why, and every decision before it (WL-REQ-1766) */
export function Approval() {
  const { approvalId } = useParams({ from: "/approvals/$approvalId" })
  const approval = useApproval(approvalId)
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <QueryPage query={approval} noun="this approval">
        {/* What is being written belongs to one approval */}
        {(detail) => <ApprovalBody key={detail.id} detail={detail} loading={approval.isFetching} />}
      </QueryPage>
    </div>
  )
}

function ApprovalBody({ detail, loading }: { detail: ApprovalDetail; loading: boolean }) {
  const impact = detail.review_kind === "impact"
  const name = detail.title || detail.entity_ref || ""
  return (
    <Page
      title={name}
      tabTitle={`Approval of ${name}`}
      chips={
        <>
          <StateChip state={detail.state ?? ""} />
          {impact ? <Chip tone="info">impact review</Chip> : null}
          {detail.exception_authorized_by ? <Chip tone="warn">self-review</Chip> : null}
        </>
      }
      meta={
        <>
          <Fact label="Approval of">
            {kindName(detail.entity_kind)} <span className="font-mono wrap-anywhere">{detail.entity_ref}</span>
          </Fact>
          {detail.project ? (
            <Fact label="Project">
              <AppLink href={`/projects/${detail.project}`}>{detail.project_name || detail.project}</AppLink>
            </Fact>
          ) : null}
          {detail.task ? (
            <Fact label="Task">
              <AppLink href={`/tasks/${detail.task}`}>{detail.task}</AppLink>
            </Fact>
          ) : null}
          {hasLane(detail) ? (
            <Fact label="Lane">
              <span className="font-mono wrap-anywhere">{detail.lane}</span>
            </Fact>
          ) : null}
          {/* On anything but a pull request the server's author is whoever asked, named next */}
          <Fact label="Author">{detail.entity_kind === "pr" ? detail.author : null}</Fact>
          <Fact label="Role needed">{detail.required_role}</Fact>
          <Fact label="Asked">
            {detail.created_by_name || detail.created_by ? `by ${detail.created_by_name || detail.created_by} ` : ""}
            <Time value={detail.created_at} />
          </Fact>
        </>
      }
    >
      <div className="flex min-w-0 flex-col gap-3">
        <p>
          {detail.url ? (
            <EntityLink approval={detail}>{detail.entity_kind === "pr" ? "Read the pull request on GitHub" : `Open the ${kindName(detail.entity_kind)}`}</EntityLink>
          ) : (
            "Worklode has no record of what this approval is about yet."
          )}
        </p>
        <p className="wrap-anywhere">
          {impact ? (isMoment(detail.reviewed_revision) ? "Approved before, as it was on " : "Approved before at version ") : isMoment(detail.subject_revision) ? `The ${kindName(detail.entity_kind)} as it was on ` : "Version "}
          <Version value={impact ? detail.reviewed_revision : detail.subject_revision} />
          {impact || !detail.compare_url ? null : (
            <>
              {" · "}
              <AppLink href={detail.compare_url} rel="noreferrer">
                Compare with the version decided before
              </AppLink>
            </>
          )}
        </p>
        {detail.upstream ? (
          <p className="wrap-anywhere">
            Opened because <ReferenceName reference={detail.upstream} /> changed, now at version <Version value={detail.upstream.revision} />
          </p>
        ) : null}
      </div>
      <Decision detail={detail} loading={loading} />
      {impact ? <ImpactNote detail={detail} /> : null}
      <Section title="Decision history" count={detail.history?.length}>
        <RowList label="Decision history">
          {(detail.history ?? []).map((entry) => (
            <HistoryRow key={entry.id} entry={entry} current={entry.id === detail.id} />
          ))}
        </RowList>
      </Section>
      <Section title="What it builds on">
        {detail.governed?.length ? (
          <ul className="flex flex-col gap-2">
            {detail.governed.map((reference) => (
              <li key={`${reference.kind} ${reference.id} ${reference.revision}`} className="wrap-anywhere">
                <ReferenceName reference={reference} /> at version <Version value={reference.revision} />
              </li>
            ))}
          </ul>
        ) : (
          <Empty>No specs, plans or rules are recorded for it.</Empty>
        )}
      </Section>
    </Page>
  )
}

function Decision({ detail, loading }: { detail: ApprovalDetail; loading: boolean }) {
  // An impact review that was sent back is over for whoever may not decide it
  const sentBack = detail.review_kind === "impact" && detail.decide?.allowed === false
  const open = detail.state === "awaiting" || (detail.state === "changes_requested" && !sentBack)
  const decided = !!detail.resolved_at || !!detail.resolving_actor
  const by = detail.resolving_actor_name || detail.resolving_actor
  const flow = detail.flow_name ? `${detail.flow_name}${detail.flow_rev ? `@${detail.flow_rev}` : ""}` : ""
  return (
    <Section title="Decision" className="items-start">
      {decided ? (
        <>
          <p className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <span>Decided{by ? ` by ${by}` : ""}</span>
            <Time value={detail.resolved_at} />
            {sourceName(detail) ? <span>{sourceName(detail)}</span> : null}
          </p>
          {detail.decision_note ? <Quote>{detail.decision_note}</Quote> : null}
          {detail.exception_authorized_by ? (
            <p>
              Self-reviewed by {detail.exception_authorized_by_name || detail.exception_authorized_by}
              {flow ? (
                <>
                  {" "}
                  under the review flow <span className="font-mono">{flow}</span>
                </>
              ) : null}
              .
            </p>
          ) : null}
        </>
      ) : (
        <p>Not decided yet.{waitsFor(detail) ? ` Waiting for ${waitsFor(detail)}.` : ""}</p>
      )}
      {open ? <Acts detail={detail} loading={loading} /> : null}
    </Section>
  )
}

/**
 * What the viewer can do here: decide an impact review, or their own work
 * where that is allowed. Any other decision is made in the Reviews queue, which
 * lists no pull request that is merged or closed.
 */
function Acts({ detail, loading }: { detail: ApprovalDetail; loading: boolean }) {
  const over = detail.pr_state
  const acts = <QueueOrButtons detail={detail} loading={loading} />
  if (!over) return acts
  return (
    <>
      <p>The pull request is already {over}, so this approval is no longer in the Reviews queue.</p>
      {decidedHere(detail) ? acts : null}
    </>
  )
}

const decidedHere = (detail: ApprovalDetail) => detail.review_kind === "impact" || detail.decide?.self_review || !detail.subject_revision

function QueueOrButtons({ detail, loading }: { detail: ApprovalDetail; loading: boolean }) {
  if (decidedHere(detail)) return <ApprovalDecision approval={detail} follow={loading} />
  if (detail.decide?.allowed === false) return <p>{asSentence(detail.decide.reason ?? "you cannot decide this approval")}</p>
  if (detail.state !== "awaiting") return null
  return (
    <p>
      Decide it in the <AppLink href="/reviews">Reviews</AppLink> queue.
    </p>
  )
}

function ImpactNote({ detail }: { detail: ApprovalDetail }) {
  const note = useNoteApproval(String(detail.id))
  const refused = detail.write_note?.allowed === false ? detail.write_note.reason : undefined
  return (
    <Section title="Impact note" className="items-start">
      {detail.note ? <Quote>{detail.note}</Quote> : <Empty>Nobody has written what the change means here.</Empty>}
      {refused ? (
        <p className="text-text-primary/75">{asSentence(refused)}</p>
      ) : (
        <ReasonForm
          label="What does the upstream change mean here?"
          submit="Save note"
          initial={detail.note ?? ""}
          onSubmit={(text) => note.mutateAsync(text)}
        />
      )}
    </Section>
  )
}

function HistoryRow({ entry, current }: { entry: ApprovalHistoryEntry; current: boolean }) {
  const by = entry.resolving_actor_name || entry.resolving_actor
  return (
    <li className="flex min-w-0 flex-col gap-1 py-4">
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
        <AppLink href={`/approvals/${entry.id}`} aria-current={current ? "page" : undefined} className="text-13 wrap-anywhere">
          {isMoment(entry.subject_revision) ? "As it was on " : "Version "}
          <SubjectVersion approval={entry} />
        </AppLink>
        <StateChip state={entry.state ?? ""} />
        {entry.review_kind === "impact" ? <Chip tone="info">impact review</Chip> : null}
        {current ? <span className="text-13 text-text-primary/75">this approval</span> : null}
      </div>
      <p className="flex flex-wrap gap-x-4 gap-y-1 text-13 text-text-primary/75">
        {hasLane(entry) ? (
          <Fact label="Lane">
            <span className="font-mono wrap-anywhere">{entry.lane}</span>
          </Fact>
        ) : null}
        {by || entry.resolved_at ? (
          <span>
            Decided{by ? ` by ${by}` : ""} <Time value={entry.resolved_at} />
          </span>
        ) : (
          <Fact label="Asked">
            <Time value={entry.created_at} />
          </Fact>
        )}
        {entry.exception_authorized_by ? <span>as a self-review</span> : null}
      </p>
      {entry.decision_note ? <Quote>{entry.decision_note}</Quote> : null}
    </li>
  )
}

function ReferenceName({ reference }: { reference: Reference }) {
  const id = <span className="font-mono">{reference.ref}</span>
  return (
    <>
      {kindName(reference.kind)} {reference.url ? <AppLink href={reference.url}>{reference.title || id}</AppLink> : reference.title}{" "}
      {reference.url && !reference.title ? null : id}
    </>
  )
}

/** What somebody wrote, with their line breaks */
function Quote({ children }: { children: string }) {
  return <blockquote className="max-w-prose border-l-2 border-divider-line/40 pl-3 wrap-anywhere whitespace-pre-wrap">{children}</blockquote>
}
