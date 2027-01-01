import type { ReactNode } from "react"
import { Badge } from "@/components/ui/badge"
import { badgeStyle } from "@/components/ui/data-table/cells"

export type Tone = "neutral" | "info" | "good" | "warn" | "bad"

const COLOR_VAR: Record<Tone, string | undefined> = {
  neutral: undefined,
  info: "--color-highlight",
  good: "--color-accent-success",
  warn: "--color-accent",
  bad: "--color-accent-warn",
}

/** A small labelled fact beside a title or in a row. The text always carries the meaning, never the colour alone (WL-REQ-335). */
export function Chip({ tone = "neutral", title, children }: { tone?: Tone; title?: string; children: ReactNode }) {
  const { className, style } = badgeStyle({ value: "", label: "", colorVar: COLOR_VAR[tone] })
  return (
    <Badge className={className} style={style} title={title}>
      {children}
    </Badge>
  )
}

// Every lifecycle word a task, document, rule, approval, review, deliverable
// or idea shows. An unknown word renders neutral, never hidden.
const STATE_TONE: Record<string, Tone> = {
  in_progress: "warn",
  in_review: "warn",
  awaiting: "warn",
  changes_requested: "bad",
  blocked: "bad",
  stale: "bad",
  failed: "bad",
  rejected: "bad",
  abandoned: "neutral",
  withdrawn: "neutral",
  superseded: "neutral",
  draft: "info",
  open: "info",
  accepted: "good",
  approved: "good",
  executed: "good",
  merged: "good",
  deployed_dev: "good",
  deployed_prod: "good",
  delivered: "good",
  completed: "good",
  resolved: "good",
  published: "good",
  updated: "good",
  deprecated: "warn",
  removed: "bad",
}

/** A stored state word, as people read it: `in_progress` shows "in progress" */
export function StateChip({ state }: { state: string }) {
  return <Chip tone={STATE_TONE[state] ?? "neutral"}>{state.replaceAll("_", " ")}</Chip>
}

// How a fact is known (WL-REQ-329)
const EVIDENCE_LABEL: Record<string, string> = {
  declared: "Declared",
  user_reported: "User-reported",
  observed: "Observed",
  recommended: "Recommended",
}

export function evidenceLabel(category: string) {
  return EVIDENCE_LABEL[category] ?? category
}

/** The evidence behind a status, beside it: the category, with what it rests on as hover text */
export function EvidenceChip({ category, summary }: { category: string; summary?: string }) {
  return <Chip title={summary}>{evidenceLabel(category)}</Chip>
}
