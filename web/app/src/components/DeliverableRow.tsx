import { type ReactNode, useState } from "react"
import { toast } from "sonner"
import { type Deliverable, useReportDeliverable } from "@/api/planning"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { AppLink } from "@/components/view/app-link"
import { StateChip } from "@/components/view/chip"
import { Row } from "@/components/view/row-list"
import { Time } from "@/components/view/time"
import { TwoStepButton } from "@/components/view/two-step-button"

/** What was last reported about a deliverable; one nobody reported on is only declared */
export function DeliverableState({ state }: { state?: string }) {
  return <StateChip state={state || "declared"} />
}

/** Stands in for what a closed project no longer offers */
export function ClosedNote() {
  return <p>This project is closed, so nothing here can change any more.</p>
}

/**
 * One declared deliverable: what it is, where it lives, and what was last
 * reported about it. A person's report is marked, so that a claim never reads
 * as a checked fact (WL-RULE-121).
 */
export function DeliverableRow({
  deliverable: d,
  states,
  marked,
  closed,
  children,
}: {
  deliverable: Deliverable
  states: string[]
  marked?: boolean
  /** The project is closed, so nothing more can be reported */
  closed?: boolean
  /** What the project's review flow says about it, under its name */
  children?: ReactNode
}) {
  return (
    <Row
      id={d.id}
      marked={marked}
      side={
        <>
          <DeliverableState state={d.reported_state} />
          {d.reported_at ? (
            <p className="text-text-primary/75">
              reported <Time value={d.reported_at} />
            </p>
          ) : null}
          {d.reported_provenance === "user_reported" ? <p className="text-text-primary/75">User-reported</p> : null}
          <p className="text-text-primary/75">
            {d.created_by ? `declared by ${d.created_by} · ` : "declared "}
            <Time value={d.created_at} />
          </p>
          {closed ? null : <ReportControl id={d.id ?? ""} name={d.name ?? ""} states={states} />}
        </>
      }
    >
      <p className="font-medium wrap-anywhere">{d.name}</p>
      {children}
      <p className="flex flex-wrap gap-x-3 gap-y-1 text-text-primary/75">
        <span className="font-mono text-xs leading-5">{d.id}</span>
      </p>
      {d.description ? <p className="max-w-prose wrap-anywhere whitespace-pre-line">{d.description}</p> : null}
      {d.artifact ? <Address label="verified by" value={d.artifact} /> : null}
      {d.label ? <Address label="identified by label" value={d.label} /> : null}
      {d.url ? (
        <p className="wrap-anywhere">
          <AppLink href={d.url} rel="noreferrer">
            {d.url}
          </AppLink>
        </p>
      ) : null}
    </Row>
  )
}

function Address({ label, value }: { label: string; value: string }) {
  return (
    <p className="wrap-anywhere text-text-primary/75">
      {label} <span className="font-mono text-xs">{value}</span>
    </p>
  )
}

/** Files the state a person sees. The server may refuse it, and its words show beside the button. */
function ReportControl({ id, name, states }: { id: string; name: string; states: string[] }) {
  const [state, setState] = useState(states[0] ?? "")
  const report = useReportDeliverable()
  async function send() {
    await report.mutateAsync({ id, state })
    toast.success(`Reported ${id} as ${state}`)
  }
  return (
    <div className="mt-1 flex flex-wrap items-center gap-2 sm:justify-end sm:[&>span]:justify-end">
      <Select value={state} onValueChange={setState}>
        <SelectTrigger aria-label={`Report a state for ${name}`}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {states.map((s) => (
            <SelectItem key={s} value={s}>
              {s}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <TwoStepButton variant="outline" confirm={`Report ${id} as ${state}`} onConfirm={send}>
        Report
      </TwoStepButton>
    </div>
  )
}
