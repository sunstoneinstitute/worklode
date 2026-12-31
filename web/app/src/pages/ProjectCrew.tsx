import { type FormEvent, useState } from "react"
import { useParams } from "@tanstack/react-router"
import { useAddCrewMember, useCancelLeadHandoff, useRemoveCrewMember, useRequestLeadHandoff } from "@/api/mutations"
import { useCrew, useLeadHandoff, useProject, useProjectCrew } from "@/api/queries"
import { TrashIcon } from "@/components/icons"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { DataTable, type DataTableColumn } from "@/components/ui/data-table"
import { Input } from "@/components/ui/input"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Main } from "@/components/view/main"
import { Why } from "@/components/view/why"
import { usePageTitle } from "@/hooks/use-page-title"
import { useSend } from "@/hooks/use-send"

type Row = { actor: string; name: string; roles: string; lead: boolean }

function getRowId(row: Row) {
  return row.actor
}

/** A project's Crew roster: who is on it, and adding and removing members (WL-REQ-1802) */
export function ProjectCrew() {
  const { projectId } = useParams({ from: "/projects/$projectId/crew" })
  const project = useProject(projectId)
  usePageTitle(project.data ? `${project.data.name}: Crew` : undefined)
  const roster = useProjectCrew(projectId)
  const handoff = useLeadHandoff(projectId)
  const remove = useRemoveCrewMember(projectId)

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
          onSelect: (_row, { removeRow }) => removeRow(),
        },
      ],
    },
  ]

  let content
  if (roster.isPending) content = <LoadingBlock label="Loading crew" className="h-64" />
  else if (!roster.data) content = <LoadError message="Couldn't load the Crew." onRetry={() => void roster.refetch()} />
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
            <Why error={remove.error} />
          </p>
        )}
        {handoff.data ? (
          <PendingHandoff projectId={projectId} handoff={handoff.data} rows={rows} />
        ) : (
          rows.some((r) => r.lead) && <RequestHandoff projectId={projectId} rows={rows} />
        )}
        <DataTable
          columns={columns}
          data={rows}
          getRowId={getRowId}
          onRemoveRow={(actor) => remove.mutate(actor)}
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
  const { sending, send } = useSend()
  const candidates = (crew.data ?? []).filter((c) => c.actor && !members.includes(c.actor))
  // Nobody can be chosen who has joined meanwhile, also by an Add whose answer got lost
  const chosen = members.includes(actor) ? "" : actor

  async function submit(event: FormEvent) {
    event.preventDefault()
    if (!(await send(() => add.mutateAsync({ actor, role, lead })))) return
    setActor("")
    setRole("")
    setLead(false)
  }

  return (
    <form onSubmit={(event) => void submit(event)} aria-busy={sending} className="flex flex-wrap items-center gap-2.5">
      <Select value={chosen} onValueChange={setActor}>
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
      <Input aria-label="Role" placeholder="Role, if not member" value={role} readOnly={sending} onChange={(e) => setRole(e.target.value)} className="w-44" />
      <label className="flex items-center gap-1.5 text-sm text-text-primary">
        <input type="checkbox" checked={lead} onChange={(e) => setLead(e.target.checked)} />
        Lead
      </label>
      <Button type="submit" size="sm" disabled={!chosen || sending}>
        Add
      </Button>
      {add.isError && (
        <span role="alert" className="text-sm text-destructive">
          <Why error={add.error} />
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
 * The pending lead-handoff ceremony (WL-REQ-1605): from → to, the steps
 * already recorded, and Cancel. Accepting and authorizing are web-session
 * acts with no API route, so this page cannot record them.
 */
function PendingHandoff({ projectId, handoff, rows }: { projectId: string; handoff: Handoff; rows: Row[] }) {
  const cancel = useCancelLeadHandoff(projectId)
  const crew = useCrew()
  // Whoever authorises need not be on this project's Crew
  const name = (actor: string) => crew.data?.find((c) => c.actor === actor)?.display_name || nameOf(rows, actor)
  const from = nameOf(rows, handoff.from ?? "")
  const to = nameOf(rows, handoff.to ?? "")
  const done = [
    handoff.outgoing_accepted_at && `${from} accepted`,
    handoff.incoming_accepted_at && `${to} accepted`,
    handoff.editor_authorized_by && `${name(handoff.editor_authorized_by)} authorised it as editor`,
    handoff.science_lead_authorized_by && `${name(handoff.science_lead_authorized_by)} authorised it as science lead`,
  ].filter(Boolean)
  return (
    <section aria-label="Pending lead handoff" className="mb-5 rounded-card bg-surface p-5 text-sm text-text-primary">
      <p className="font-medium">
        {to} is to take over as lead from {from}
      </p>
      <p className="mt-1.5">{done.length ? done.join(", ") : "Neither of them has accepted yet."}</p>
      <div className="mt-2.5 flex items-center gap-2.5">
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
