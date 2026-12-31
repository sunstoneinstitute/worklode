import { type ReactNode, useEffect, useRef } from "react"
import { type AcceptedDrafts, type DocDraft, type DocPage, useAcceptDrafts } from "@/api/docs"
import { ruleAnchor } from "@/components/document/use-doc-address"
import { AppLink } from "@/components/view/app-link"
import { TwoStepButton } from "@/components/view/two-step-button"
import { Button } from "@/components/ui/button"
import { usePersonName } from "@/hooks/use-person-name"
import { listed } from "@/lib/sentence"

// What stands above a spec's text while its rules have drafts (WL-REQ-1924, WL-REQ-1925)

const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? "" : "s"}`

/** Says beside a text without the drafts that there are some, and leads to them */
export function DraftsNotice({ drafts, onShow }: { drafts: DocDraft[]; onShow: () => void }) {
  return (
    <div role="group" aria-label="Draft changes" className="flex flex-col items-start gap-2 rounded-card bg-surface p-4">
      <p>
        <strong className="font-medium">
          {count(drafts.length, "rule")} in this spec {drafts.length === 1 ? "has" : "have"} draft changes
        </strong>
        , which this text does not show.
      </p>
      <DraftList label="Rules with draft changes" drafts={drafts} />
      <Button type="button" size="sm" variant="outline" onClick={onShow}>
        Show the drafts
      </Button>
    </div>
  )
}

/** Accepts the drafts the reader owns, as the page shows them, and names the others with who may accept them */
export function AcceptDrafts({ page, onDone }: { page: DocPage; onDone: (outcome: AcceptedDrafts) => void }) {
  const accept = useAcceptDrafts(page.id ?? 0)
  const person = usePersonName()
  const drafts = page.drafts?.rules ?? []
  const mine = drafts.filter((draft) => draft.mine)
  const others = drafts.filter((draft) => !draft.mine)
  return (
    <div role="group" aria-label="Accept drafts" className="flex flex-col items-start gap-3 rounded-card bg-surface p-4">
      <p>This text has the drafts of its rules in place. A bar in the margin marks each one.</p>
      <TwoStepButton
        confirm={`Accept ${count(mine.length, "draft")} of rules in ${page.ref}`}
        disabledReason={page.drafts?.accept?.reason}
        onConfirm={async () => onDone(await accept.mutateAsync(mine))}
      >
        Accept {count(mine.length, "draft")}
      </TwoStepButton>
      {mine.length > 0 ? (
        <div className="flex flex-wrap gap-x-4 gap-y-1">
          <span className="text-text-primary/75">Yours to accept:</span>
          <DraftList label="Yours to accept" drafts={mine} />
        </div>
      ) : null}
      {others.length > 0 ? (
        <div className="flex flex-wrap gap-x-4 gap-y-1">
          <span className="text-text-primary/75">For others to accept:</span>
          <DraftList label="For others to accept" drafts={others} after={({ owner }) => (owner ? `owner ${person(owner)}` : "no owner")} />
        </div>
      ) : null}
    </div>
  )
}

function DraftList({ label, drafts, after }: { label: string; drafts: DocDraft[]; after?: (draft: DocDraft) => string }) {
  return (
    <ul aria-label={label} className="flex min-w-0 flex-wrap gap-x-4 gap-y-1">
      {drafts.map((draft) => (
        <li key={draft.rule} className="wrap-anywhere">
          <AppLink href={`#${ruleAnchor(draft.rule)}`}>{[draft.number, draft.heading].filter(Boolean).join(" ")}</AppLink>
          {after ? ` (${after(draft)})` : null}
        </li>
      ))}
    </ul>
  )
}

/** What came of an accept, until the reader does something else */
export function DraftsOutcome({ outcome, page }: { outcome: AcceptedDrafts; page: DocPage }) {
  const line = useRef<HTMLParagraphElement>(null)
  // The button that had the focus is gone, or can no longer be pressed. The
  // reader may move on from here, so the line takes the focus only once.
  useEffect(() => line.current?.focus(), [outcome])
  if ("changed" in outcome) {
    const section = (rule: string) => page.contents?.find((s) => s.rule === rule)
    return (
      <div role="alert" className="flex flex-col gap-2 rounded-card border border-accent-warn p-4">
        <p>
          <strong className="font-medium">Nothing was accepted</strong>, because someone changed {outcome.changed.length === 1 ? "this rule" : "these rules"} after the page showed you the text. The page now has the newest text.
        </p>
        <ul aria-label="Rules that changed" className="flex flex-wrap gap-x-4 gap-y-1">
          {outcome.changed.map((rule) => (
            <li key={rule}>
              <AppLink href={section(rule) ? `#${ruleAnchor(rule)}` : `/rules/${rule}`}>{[section(rule)?.number, section(rule)?.heading ?? rule].filter(Boolean).join(" ")}</AppLink>
            </li>
          ))}
        </ul>
      </div>
    )
  }
  const versions: ReactNode = outcome.specs.length > 0 ? ` ${listed(outcome.specs.map(({ ref, version }) => `${ref} is now version ${version}`))}.` : null
  return (
    <p role="status" tabIndex={-1} ref={line} className="outline-none">
      Accepted {count(outcome.count, "draft")}.{versions}
    </p>
  )
}
