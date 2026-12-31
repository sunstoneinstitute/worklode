import { Fragment, type ReactNode, useEffect, useRef } from "react"
import { type AcceptedDrafts, type DocDraft, type DocPage, useAcceptDrafts } from "@/api/docs"
import { ruleAnchor } from "@/components/document/use-doc-address"
import { AppLink } from "@/components/view/app-link"
import { TwoStepButton } from "@/components/view/two-step-button"
import { Button } from "@/components/ui/button"
import { usePersonName } from "@/hooks/use-person-name"
import { listed } from "@/lib/sentence"

// What stands above a spec's text while its rules have drafts (WL-REQ-1924, WL-REQ-1925)

/** More rules than this are counted where an accept takes their drafts along */
const NAMED = 5
type Accept = NonNullable<DocPage["accept"]>

const newerDrafts = (rules: string[]) => `the newer ${rules.length === 1 ? "draft" : "drafts"} of ${rules.length > NAMED ? `${rules.length} rules` : listed(rules)}`

/** Ends the question of an accept that takes newer drafts of rules along (WL-REQ-1296, WL-REQ-1337) */
export const andDrafts = (accept: Accept | undefined) => (accept?.drafts?.length ? ` and ${newerDrafts(accept.drafts)}` : "")

/** Says beside such an accept that it takes them along, and leads to them. `act` is "Accepting this spec". */
export function AlsoAccepts({ act, accept, page }: { act: string; accept: Accept | undefined; page: DocPage }) {
  const rules = accept?.drafts ?? []
  if (!accept?.allowed || rules.length === 0) return null
  const inView = (page.drafts?.rules ?? []).filter(({ rule }) => rules.includes(rule!))
  // A candidate can arrange a rule that the spec does not
  const elsewhere = rules.filter((ref) => !inView.some(({ rule }) => rule === ref))
  return (
    <p>
      {act} also accepts {newerDrafts(rules)}.
      {elsewhere.length > 0 ? <> See {elsewhere.map((ref, i) => <Fragment key={ref}>{i ? ", " : null}<AppLink href={`/rules/${ref}`}>{ref}</AppLink></Fragment>)}.</> : null}
      {inView.length > 0 && page.view !== "drafts" ? <> <AppLink href={`${page.path}?view=drafts#${ruleAnchor(inView[0].rule)}`}>Show the drafts</AppLink></> : null}
    </p>
  )
}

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
        {/* Disabled, with the reason, when none of them is the reader's */}
        Accept {mine.length > 0 ? count(mine.length, "draft") : "drafts"}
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
          <strong className="font-medium">Nothing was accepted</strong>, because someone changed {outcome.changed.length === 1 ? "this rule" : "these rules"} after the page showed you the text. {outcome.now}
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
