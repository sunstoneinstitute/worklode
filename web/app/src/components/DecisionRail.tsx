import type { ReactNode } from "react"
import { type ProjectCockpit, useProjectCockpit } from "@/api/projectcockpit"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { LoadingBlock } from "@/components/ui/load-state"
import { AppLink } from "@/components/view/app-link"
import { EvidenceChip } from "@/components/view/chip"
import { FactCard } from "@/components/view/fact-card"
import { ShortList } from "@/components/view/short-list"
import { initials } from "@/lib/initials"
import { formatAmount, formatCount } from "@/lib/money"
import { asWords } from "@/lib/words"

/**
 * The Overview's side panel (WL-REQ-336, WL-REQ-339): the one next decision,
 * the one thing to unblock first, and what agents may do and have spent.
 * It follows the task list in the document, so it comes last on a phone
 * (WL-REQ-1761). ProjectDirection reports a failed load.
 */
export function DecisionRail({ projectId }: { projectId: string }) {
  const { data, isPending } = useProjectCockpit(projectId)
  if (!data && !isPending) return null
  const exception = data?.secondary_concerns?.[0]
  return (
    <aside
      aria-label="Decisions and exceptions"
      className="flex min-w-0 flex-col gap-4 lg:col-span-4 lg:py-page lg:pr-page"
    >
      {data ? (
        <>
          {data.next_decision ? <NextDecision decision={data.next_decision} /> : null}
          {exception ? <Exception concern={exception} /> : null}
          <Automation totals={data.cost?.totals ?? []} />
        </>
      ) : (
        <LoadingBlock label="Loading decisions and exceptions" className="h-48" />
      )}
    </aside>
  )
}

function NextDecision({ decision }: { decision: NonNullable<ProjectCockpit["next_decision"]> }) {
  const accountable = decision.accountable_actor?.name || decision.accountable
  return (
    <FactCard title="Next decision">
      <p className="text-lg leading-snug font-medium wrap-anywhere">{decision.title}</p>
      {accountable ? (
        <p className="flex min-w-0 items-center gap-2">
          <Avatar className="size-6" aria-hidden="true">
            <AvatarFallback className="text-xs">{initials(accountable)}</AvatarFallback>
          </Avatar>
          <span className="min-w-0 wrap-anywhere">{accountable} decides</span>
        </p>
      ) : null}
      {decision.readiness ? (
        <div>
          <h3 className="text-text-primary/75">What it rests on</h3>
          <p className="wrap-anywhere whitespace-pre-line">{asWords(decision.readiness)}</p>
        </div>
      ) : null}
    </FactCard>
  )
}

function Exception({ concern }: { concern: NonNullable<ProjectCockpit["secondary_concerns"]>[number] }) {
  const { category = "", summary } = concern.evidence ?? {}
  return (
    <FactCard title="Unblock first" aside={<EvidenceChip category={category} />}>
      <p className="font-medium wrap-anywhere">
        <AppLink href={concern.url ?? ""}>{concern.title}</AppLink>
      </p>
      <p className="wrap-anywhere text-text-primary/75">{summary}</p>
      {concern.holds?.length ? (
        <ShortList items={concern.holds} label="Tasks it holds up" more="more held up">
          {(task) => (
            <>
              <AppLink href={task.url ?? ""}>{task.title}</AppLink>
              <span className="block text-13 text-text-primary/75">
                {task.id} · {task.priority} priority
                {task.waits_for?.length ? ` · waits for ${task.waits_for.join(", ")}` : null}
              </span>
            </>
          )}
        </ShortList>
      ) : null}
    </FactCard>
  )
}

type CostTotal = NonNullable<NonNullable<ProjectCockpit["cost"]>["totals"]>[number]

function Automation({ totals }: { totals: CostTotal[] }) {
  const unpriced = totals.reduce((sum, total) => sum + (total.unpriced_tokens ?? 0), 0)
  return (
    <FactCard title="Agent limits and spend">
      <dl className="flex flex-col gap-2">
        <Line term="Policy">not configured</Line>
        <Line term="Budget">not configured</Line>
        {totals.length === 0 ? <Line term="Agent spend, 30 days">none recorded</Line> : null}
        {totals.map((total) => (
          <div key={total.currency} className="flex flex-col gap-2">
            <Line term="Agent spend, 30 days">
              {total.currency} {formatAmount(total.cost_amount)}
            </Line>
            <Line term="of which outside any task">
              {total.currency} {formatAmount(total.overhead?.cost_amount)}
            </Line>
          </div>
        ))}
      </dl>
      {totals.length > 0 ? (
        <p className="text-13 text-text-primary/75">
          Outside any task means an agent worked without a claimed task, such as a quick fix in the main checkout, or went on after its
          claim ran out.
          {unpriced > 0 ? ` The spend leaves out ${formatCount(unpriced)} tokens from models with no price on file.` : null}
        </p>
      ) : null}
    </FactCard>
  )
}

function Line({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="flex flex-wrap justify-between gap-x-4">
      <dt className="text-text-primary/75">{term}</dt>
      <dd className="font-medium">{children}</dd>
    </div>
  )
}
