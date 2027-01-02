import type { ReactNode } from "react"
import type { Approval } from "@/api/approvals"
import { AppLink } from "@/components/view/app-link"
import { Chip } from "@/components/view/chip"
import { Fact } from "@/components/view/page"
import { Row } from "@/components/view/row-list"
import { Time } from "@/components/view/time"
import { shortProjectName } from "@/lib/words"
import { ApprovalDecision } from "./ApprovalDecision"
import { Lane } from "./Lane"
import { SubjectVersion, Version } from "./Version"
import { isMoment, kindName, subjectName, waitsFor } from "./words"

/** One approval that waits for a decision: what it is about, who it waits for, and the decision itself (WL-REQ-1765). `loading` is whether its list is still being read. */
export function ApprovalRow({ approval, inProject = false, loading, onDecided }: { approval: Approval; inProject?: boolean; loading: boolean; onDecided?: () => void }) {
  const version = approval.subject_revision
  return (
    <Row side={<ApprovalDecision approval={approval} atEnd follow={loading} onDecided={onDecided} />}>
      <p className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
        <EntityLink approval={approval} />
        {approval.review_kind === "impact" ? <Chip tone="info">impact review</Chip> : null}
      </p>
      <p className="flex flex-wrap gap-x-4 gap-y-1.5 text-13 wrap-anywhere text-text-primary/75">
        <span>
          {kindName(approval.entity_kind)} <span className="font-mono">{approval.entity_ref}</span>
        </span>
        {approval.project && !inProject ? <AppLink href={`/projects/${approval.project}`}>{shortProjectName(approval.project_name) || approval.project}</AppLink> : null}
        {approval.task ? <AppLink href={`/tasks/${approval.task}`}>{approval.task}</AppLink> : null}
        {/* A pull request's version is a commit, named here as GitHub does; its approval page has it in full. An impact review's is a pair. */}
        {version && (approval.entity_kind !== "pr" || approval.review_kind !== "impact") ? (
          <Fact label={approval.entity_kind === "pr" ? "Commit" : isMoment(version) ? "As it was on" : "Version"}>
            {approval.entity_kind === "pr" ? <Version value={version.slice(0, 7)} /> : <SubjectVersion approval={approval} />}
          </Fact>
        ) : null}
        <Lane approval={approval} />
        <Fact label="Waiting for">{waitsFor(approval)}</Fact>
        <Fact label="Asked">
          <Time value={approval.created_at} age />
        </Fact>
        <AppLink href={`/approvals/${approval.id}`} aria-label={`History of ${subjectName(approval)}`}>
          History
        </AppLink>
      </p>
      {/* The answer to an impact review judges this */}
      {approval.review_kind === "impact" && approval.note ? (
        <p className="max-w-prose wrap-anywhere whitespace-pre-wrap">
          <span className="font-medium">What the change means here:</span> {approval.note}
        </p>
      ) : null}
    </Row>
  )
}

/** The entity's title, linked to where it is read: GitHub for a pull request, a page of its own otherwise */
export function EntityLink({ approval, children }: { approval: Approval; children?: ReactNode }) {
  const name = children ?? (approval.title || approval.entity_ref)
  if (!approval.url) return <span className="font-medium wrap-anywhere">{name}</span>
  return (
    <AppLink href={approval.url} rel="noreferrer" className="font-medium wrap-anywhere">
      {name}
    </AppLink>
  )
}
