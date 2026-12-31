import { type ReactNode, useState } from "react"
import { toast } from "sonner"
import { type Deliverable, useReportDeliverable } from "@/api/planning"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { AppLink } from "@/components/view/app-link"
import { StateChip } from "@/components/view/chip"
import { People } from "@/components/view/names"
import { Row } from "@/components/view/row-list"
import { Time } from "@/components/view/time"
import { TwoStepButton } from "@/components/view/two-step-button"
import { versionLabel } from "@/lib/signoffs"

/** What was last reported about a deliverable; one nobody reported on is only declared */
export function DeliverableState({ state }: { state?: string }) {
  return <StateChip state={state || "declared"} />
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
  version = d.version,
  readOnly,
  children,
}: {
  deliverable: Deliverable
  states: string[]
  marked?: boolean
  /** The version the row shows, which a report is about */
  version?: string
  /** The viewer cannot report on it */
  readOnly?: boolean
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
            declared{" "}
            {d.created_by ? (
              <>
                by <People ids={[d.created_by]} /> ·{" "}
              </>
            ) : null}
            <Time value={d.created_at} />
          </p>
          {readOnly ? null : <ReportControl id={d.id ?? ""} name={d.name ?? ""} version={version} states={states} />}
        </>
      }
    >
      <p className="font-medium wrap-anywhere">{d.name}</p>
      {children}
      <p className="flex flex-wrap gap-x-3 gap-y-1 text-text-primary/75">
        <span className="font-mono text-xs leading-5">{d.id}</span>
      </p>
      {d.description ? <p className="max-w-prose wrap-anywhere whitespace-pre-line">{d.description}</p> : null}
      {d.artifact ? <Address label="Checked at" value={d.artifact} /> : null}
      {d.label ? <Address label="Recognised by the label" value={d.label} /> : null}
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
function ReportControl({ id, name, version, states }: { id: string; name: string; version?: string; states: string[] }) {
  const [state, setState] = useState(states[0] ?? "")
  const report = useReportDeliverable()
  async function send() {
    await report.mutateAsync({ id, state, version })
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
      <TwoStepButton subject={version} variant="outline" confirm={`Report ${version ? `${versionLabel(version)} of ${id}` : id} as ${state}`} onConfirm={send}>
        Report
      </TwoStepButton>
    </div>
  )
}
