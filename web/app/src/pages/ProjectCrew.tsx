import { type FormEvent, useState } from "react"
import { useParams } from "@tanstack/react-router"
import { useAddCrewMember, useAnswerLeadHandoff, useCancelLeadHandoff, useRemoveCrewMember, useRequestLeadHandoff } from "@/api/mutations"
import { useCrew, useLeadHandoff, useProject, useProjectCrew } from "@/api/queries"
import { TrashIcon } from "@/components/icons"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { DataTable, type DataTableColumn } from "@/components/ui/data-table"
import { Input } from "@/components/ui/input"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Main } from "@/components/view/main"
import { TwoStepButton } from "@/components/view/two-step-button"
import { usePageTitle } from "@/hooks/use-page-title"
import { listed } from "@/lib/sentence"

type Row = { actor: string; name: string; roles: string; lead: boolean }

function getRowId(row: Row) {
  return row.actor
}

/** A ref for what takes the focus once, as it appears */
function takeFocus(element: HTMLElement | null) {
  element?.focus()
}

/** A project's Crew roster: who is on it, and adding and removing members (WL-REQ-1802) */
export function ProjectCrew() {
  const { projectId } = useParams({ from: "/projects/$projectId/crew" })
  const project = useProject(projectId)
  usePageTitle(project.data ? `${project.data.name}: Crew` : undefined)
  const roster = useProjectCrew(projectId)
  const handoff = useLeadHandoff(projectId)
  const remove = useRemoveCrewMember(projectId)
  // Who the viewer has just made the lead
  const [moved, setMoved] = useState("")

  const columns: DataTableColumn<Row>[] = [
    { key: "name", label: "Name", type: "text", width: "w-70", filterable: false },
    { key: "roles", label: "Roles", type: "text", filterable: false },
    {
      key: "lead",
      label: "Lead",
      type: "custom",
      width: "w-30",
      sortable: false,
      filterable: false,
      render: (row) => (row.lead ? <Badge>Lead</Badge> : null),
    },
    {
      key: "actions",
      label: "",
      type: "actions",
      actions: [
        {
          id: "remove",
          label: "Remove",
          icon: <TrashIcon size={18} />,
          variant: "destructive",
          confirm: (row) => `Remove ${row.name} from the Crew?`,
          when: (row) => !row.lead,
          onSelect: (row) => remove.mutate(row.actor),
        },
      ],
    },
  ]

  let content
  if (roster.isPending) content = <LoadingBlock label="Loading crew" className="h-64" />
  else if (roster.isError)
    content = <LoadError message="Couldn't load the Crew." onRetry={() => void roster.refetch()} />
  else {
    const rows: Row[] = roster.data.map((m) => ({
      actor: m.actor ?? "",
      name: m.display_name || (m.actor ?? ""),
      roles: (m.roles ?? []).join(", "),
      lead: m.lead ?? false,
    }))
    content = (
      <>
        {remove.isError && (
          <p role="alert" className="mb-5 rounded-card bg-surface p-5 text-sm text-destructive">
            {remove.error.message}
          </p>
        )}
        {moved && rows.some((r) => r.lead && r.actor === moved) && !handoff.data && (
          // The button that had the focus is gone with the handoff
          <p role="status" tabIndex={-1} ref={takeFocus} className="mb-5 rounded-card bg-surface p-5 text-sm font-medium text-text-primary outline-none">
            {nameOf(rows, moved)} is the lead now.
          </p>
        )}
        {handoff.data ? (
          <PendingHandoff projectId={projectId} handoff={handoff.data} rows={rows} onMoved={setMoved} />
        ) : (
          rows.some((r) => r.lead) && <RequestHandoff projectId={projectId} rows={rows} />
        )}
        <DataTable
          // The table copies `data` when it mounts; a new key per fetch shows a refetch
          key={roster.dataUpdatedAt}
          columns={columns}
          data={rows}
          getRowId={getRowId}
          title="Crew"
          titleAs="h1"
          toolbarActions={<AddCrewMember projectId={projectId} members={rows.map((r) => r.actor)} />}
        />
        {rows.length === 0 && <p className="p-5 text-sm text-text-primary">No Crew yet</p>}
      </>
    )
  }

  return <Main className="p-5 pt-8 lg:p-page">{content}</Main>
}

function AddCrewMember({ projectId, members }: { projectId: string; members: string[] }) {
  const crew = useCrew()
  const add = useAddCrewMember(projectId)
  const [actor, setActor] = useState("")
  const [role, setRole] = useState("")
  const [lead, setLead] = useState(false)
  const candidates = (crew.data ?? []).filter((c) => c.actor && !members.includes(c.actor))

  function submit(event: FormEvent) {
    event.preventDefault()
    add.mutate(
      { actor, role, lead },
      {
        onSuccess: () => {
          setActor("")
          setRole("")
          setLead(false)
        },
      },
    )
  }

  return (
    <form onSubmit={submit} className="flex flex-wrap items-center gap-2.5">
      <Select value={actor} onValueChange={setActor}>
        <SelectTrigger aria-label="Person" className="w-48">
          <SelectValue placeholder="Person" />
        </SelectTrigger>
        <SelectContent>
          {candidates.map((c) => (
            <SelectItem key={c.actor} value={c.actor ?? ""}>
              {c.display_name || c.actor}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <Input aria-label="Role" placeholder="Role, if not member" value={role} onChange={(e) => setRole(e.target.value)} className="w-44" />
      <label className="flex items-center gap-1.5 text-sm text-text-primary">
        <input type="checkbox" checked={lead} onChange={(e) => setLead(e.target.checked)} />
        Lead
      </label>
      <Button type="submit" size="sm" disabled={!actor || add.isPending}>
        Add
      </Button>
      {add.isError && (
        <span role="alert" className="text-sm text-destructive">
          {add.error.message}
        </span>
      )}
    </form>
  )
}

type Handoff = NonNullable<ReturnType<typeof useLeadHandoff>["data"]>

function nameOf(rows: Row[], actor: string) {
  return rows.find((r) => r.actor === actor)?.name || actor
}

/**
 * The pending lead handoff (WL-REQ-1605): who hands over to whom, who has
 * answered and who is still to. Both leads accept it; an editor and a science
 * lead together can authorise it for a lead who is unavailable. The server says
 * which of these the viewer may do, and why not.
 */
function PendingHandoff({ projectId, handoff, rows, onMoved }: { projectId: string; handoff: Handoff; rows: Row[]; onMoved: (lead: string) => void }) {
  const accept = useAnswerLeadHandoff(projectId, "accept")
  const authorize = useAnswerLeadHandoff(projectId, "authorize")
  const cancel = useCancelLeadHandoff(projectId)
  const crew = useCrew()
  // Whoever authorises need not be on this project's Crew any more
  const name = (actor = "") => crew.data?.find((c) => c.actor === actor)?.display_name || nameOf(rows, actor)
  const from = name(handoff.from)
  const to = name(handoff.to)
  const { editor_authorized_by: editor, science_lead_authorized_by: scienceLead } = handoff
  const done = [
    handoff.outgoing_accepted_at && `${from} accepted`,
    handoff.incoming_accepted_at && `${to} accepted`,
    editor && `${name(editor)} authorised it as editor`,
    scienceLead && `${name(scienceLead)} authorised it as science lead`,
  ].filter((step): step is string => !!step)

  async function answer(step: typeof accept) {
    const { state } = await step.mutateAsync(handoff.id ?? 0)
    if (state === "completed") onMoved(handoff.to ?? "")
  }
  const act = (verb: string, offer: Handoff["accept"]) => `${verb} that ${to} takes over as lead${offer?.completes ? " now" : ""}`

  return (
    <section aria-label="Pending lead handoff" className="mb-5 flex flex-col gap-1.5 rounded-card bg-surface p-5 text-sm text-text-primary">
      <p className="font-medium">
        {to} is to take over as lead from {from}
      </p>
      {done.length > 0 && <p>{listed(done)}.</p>}
      <p>{waitsFor(handoff, from, to)}</p>
      {/* On the right, where the reasons, which open leftwards, have room */}
      <div className="mt-1 flex flex-wrap items-start gap-2.5 sm:justify-end">
        <TwoStepButton size="sm" confirm={act("Accept", handoff.accept)} disabledReason={handoff.accept?.reason} onConfirm={() => answer(accept)}>
          Accept
        </TwoStepButton>
        <TwoStepButton size="sm" variant="outline" confirm={act("Authorise", handoff.authorize)} disabledReason={handoff.authorize?.reason} onConfirm={() => answer(authorize)}>
          Authorise
        </TwoStepButton>
        <Button size="sm" variant="outline" disabled={cancel.isPending} onClick={() => cancel.mutate()}>
          Cancel handoff
        </Button>
        {cancel.isError && (
          <span role="alert" className="text-destructive">
            {cancel.error.message}
          </span>
        )}
      </div>
    </section>
  )
}

/** Whose answers a pending handoff still needs */
function waitsFor(handoff: Handoff, from: string, to: string) {
  const { editor_authorized_by: editor, science_lead_authorized_by: scienceLead } = handoff
  const next = handoff.incoming_accepted_at ? [] : [to]
  if (handoff.outgoing_accepted_at || (editor && scienceLead)) return `Waiting for ${listed(next)} to accept.`
  if (!editor && !scienceLead) {
    return `Waiting for ${listed([from, ...next])} to accept. If ${from} is unavailable, an editor and a science lead can authorise it instead.`
  }
  const standIn = `${from} to accept or ${editor ? "a science lead" : "an editor"} to authorise it too`
  return `Waiting for ${next.length > 0 ? `${to} to accept, and for ` : ""}${standIn}.`
}

/** Asks for the lead to move to another Crew member; the move waits for the ceremony */
function RequestHandoff({ projectId, rows }: { projectId: string; rows: Row[] }) {
  const request = useRequestLeadHandoff(projectId)
  const [to, setTo] = useState("")
  const candidates = rows.filter((r) => !r.lead)

  function submit(event: FormEvent) {
    event.preventDefault()
    request.mutate(to, { onSuccess: () => setTo("") })
  }

  return (
    <form aria-label="Hand off lead" onSubmit={submit} className="mb-5 flex flex-wrap items-center gap-2.5 text-sm">
      <span className="text-text-primary">Hand off lead to</span>
      <Select value={to} onValueChange={setTo}>
        <SelectTrigger aria-label="New lead" className="w-48">
          <SelectValue placeholder="Crew member" />
        </SelectTrigger>
        <SelectContent>
          {candidates.map((c) => (
            <SelectItem key={c.actor} value={c.actor}>
              {c.name}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <Button type="submit" size="sm" disabled={!to || request.isPending}>
        Request
      </Button>
      {request.isError && (
        <span role="alert" className="text-destructive">
          {request.error.message}
        </span>
      )}
    </form>
  )
}
