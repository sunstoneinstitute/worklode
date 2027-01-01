import type { ReactNode } from "react"
import { ExternalLinkIcon } from "lucide-react"
import type { ReviewPull, ReviewRound } from "@/api/changereview"
import type { Review } from "@/api/queries"
import { CheckIcon, GroupIcon, HistoryIcon, ImportantIcon, PendingIcon } from "@/components/icons"
import { Badge } from "@/components/ui/badge"
import { badgeStyle } from "@/components/ui/data-table/cells"
import { Time } from "@/components/view/time"
import { covers, pullKey, pullName } from "./change"
import { Prose } from "./Prose"

/** The gate's states in plain words (WL-REQ-1777) */
const STATES = {
  approved: { label: "Approved", colorVar: "--color-accent-success", Icon: CheckIcon },
  rejected: { label: "Changes requested", colorVar: "--color-accent-warn", Icon: ImportantIcon },
  needs_person: { label: "Needs a person", colorVar: "--color-accent", Icon: GroupIcon },
  outdated: { label: "New commits since the last verdict", colorVar: "--color-accent", Icon: HistoryIcon },
  missing: { label: "No verdict yet", colorVar: "--color-highlight", Icon: PendingIcon },
} as const

function consequence(mode: string | undefined, approved: boolean): string {
  if (mode === "advisory") return "The review gate is advisory here. The verdict blocks nothing."
  if (mode === "off") return "The review gate is off for this project. The verdict blocks nothing."
  if (mode === "enforce") return approved ? "It merges by itself once its checks pass." : "It cannot merge until it is approved."
  return ""
}

const VERDICTS: Record<string, string> = { approved: "approved", changes_requested: "requested changes" }

/** What the change is waiting for, who said so, and where its pull requests are */
export function GatePanel({ review, pulls, nameOf }: { review: Review; pulls: ReviewPull[]; nameOf: (actor: string | undefined) => string }) {
  const gate = review.gate
  const state = STATES[(gate?.state ?? "") as keyof typeof STATES]
  const closed = review.state === "closed"
  const verdicts = (review.rounds ?? []).filter((r) => r.verdict).reverse()
  const [latest, ...earlier] = verdicts
  // Why an approved change has not merged yet, by pull request
  const held = closed || gate?.state !== "approved" ? [] : pulls.filter((p) => p.landing)
  // The gate names them only while it waits for a person; before that they are in the reviewers' verdicts
  const needs = gate?.needs_person?.length ? gate.needs_person : [...new Set((review.rounds ?? []).filter((r) => covers(r.heads, pulls)).flatMap((r) => r.needs_person ?? []))]
  const reasons = needs.length && pulls.length && !closed && gate?.state !== "approved" ? (
    <ul className="ml-5 list-disc">
      {needs.map((reason) => (
        <li key={reason} className="[overflow-wrap:anywhere]">
          {reason}
        </li>
      ))}
    </ul>
  ) : null
  return (
    <section aria-label="Verdict" className="flex flex-col gap-3 rounded-card border bg-surface p-4 text-sm lg:p-5">
      {closed ? (
        <p className="text-base font-medium">
          This review is closed{review.closed_at ? <> (<Time value={review.closed_at} age />)</> : null}.
        </p>
      ) : null}
      {state ? (
        <Badge {...badgeStyle({ value: "", label: state.label, colorVar: state.colorVar })} className="h-auto max-w-full px-3 py-1.5 text-base whitespace-normal">
          <state.Icon size={20} />
          {state.label}
        </Badge>
      ) : closed ? null : (
        <p className="text-base font-medium">{review.state === "approved" ? "Approved" : review.state === "changes_requested" ? "Changes requested" : "No verdict yet"}</p>
      )}
      {gate && pulls.length ? (
        <p className="[overflow-wrap:anywhere]">
          {sentence(needs.length ? gate.summary?.replace(`: ${needs.join(", ")}`, "") : gate.summary)} {closed || held.length ? null : <span className="text-muted-foreground">{consequence(gate.mode, gate.state === "approved")}</span>}
        </p>
      ) : null}
      {held.length ? (
        <div>
          <p className="font-medium">Not merged yet:</p>
          <ul className="ml-5 list-disc">
            {held.map((p) => (
              <li key={pullKey(p)} className="[overflow-wrap:anywhere]">
                {pulls.length > 1 ? `${pullName(p)}: ` : ""}
                {sentence(p.landing)}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
      {/* What a person is needed for matters most while that is what it waits for */}
      {!reasons ? null : gate?.state === "needs_person" ? (
        <div>
          <p className="font-medium">Why a person must approve it too:</p>
          {reasons}
        </div>
      ) : (
        <Fold label="Why a person must approve it too">{reasons}</Fold>
      )}
      {pulls.length ? (
        <ul className="flex flex-wrap gap-2">
          {pulls.map((p) => (
            <li key={pullKey(p)}>
              <a href={p.url} target="_blank" rel="noreferrer" className="flex min-h-11 items-center gap-2 rounded-full border border-input px-4 font-medium [overflow-wrap:anywhere] hover:bg-muted">
                {pullName(p)}
                {p.draft ? <span className="font-normal text-muted-foreground">draft</span> : null}
                <ExternalLinkIcon className="size-4 shrink-0" aria-hidden="true" />
                <span className="sr-only">on GitHub, in a new tab</span>
              </a>
            </li>
          ))}
        </ul>
      ) : closed ? null : (
        <p>This change has no open pull request, so there is nothing to approve yet.</p>
      )}
      {latest ? (
        <div className="flex flex-col gap-1 border-t pt-3">
          <Verdict round={latest} pulls={pulls} nameOf={nameOf} />
          {earlier.length ? (
            <Fold label={earlier.length === 1 ? "1 earlier verdict" : `${earlier.length} earlier verdicts`}>
              <ul className="flex flex-col gap-3">
                {earlier.map((r) => (
                  <li key={r.round}>
                    <Verdict round={r} pulls={pulls} nameOf={nameOf} />
                  </li>
                ))}
              </ul>
            </Fold>
          ) : null}
        </div>
      ) : null}
    </section>
  )
}

/** The server's summary is a phrase with no full stop */
const sentence = (text = "") => (/[^.!?]$/.test(text) ? `${text}.` : text)

function Verdict({ round, pulls, nameOf }: { round: ReviewRound; pulls: ReviewPull[]; nameOf: (actor: string | undefined) => string }) {
  const outdated = pulls.length > 0 && !covers(round.heads, pulls)
  return (
    <div className="flex flex-col gap-1">
      <p>
        <span className="font-medium">{nameOf(round.actor)}</span> {VERDICTS[round.verdict ?? ""] ?? round.verdict}
        {round.self_review ? " (their own agent wrote it)" : ""}
        <span className="text-muted-foreground">
          {" "}
          <Time value={round.submitted_at} age />
          {outdated ? ", on earlier commits" : ""}
        </span>
      </p>
      {round.overall_note ? <Prose text={round.overall_note} /> : null}
    </div>
  )
}

/** Content folded away behind a 44px line */
export function Fold({ label, children }: { label: string; children: ReactNode }) {
  return (
    <details className="group/fold">
      <summary className="flex min-h-11 cursor-pointer items-center underline decoration-from-font underline-offset-2">{label}</summary>
      <div className="pt-1 pb-2">{children}</div>
    </details>
  )
}
