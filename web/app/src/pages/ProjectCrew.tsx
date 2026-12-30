import { type FormEvent, useState } from "react"
import { useParams } from "@tanstack/react-router"
import {
  useAddCrewMember,
  useCancelLeadHandoff,
  useHandoffStep,
  useRemoveCrewMember,
  useRequestLeadHandoff,
} from "@/api/mutations"
import {
  useContributors,
  useCrew,
  useCrewHistory,
  useCrewInvitations,
  useLeadHandoff,
  useMe,
  useProjectCrew,
} from "@/api/queries"
import { TrashIcon } from "@/components/icons"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { DataTable, type DataTableColumn } from "@/components/ui/data-table"
import { Input } from "@/components/ui/input"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"

type Row = { actor: string; name: string; roles: string; lead: boolean }

function getRowId(row: Row) {
  return row.actor
}

/** A project's Crew roster: who is on it, and adding and removing members (WL-REQ-1802) */
export function ProjectCrew() {
  const { projectId } = useParams({ from: "/projects/$projectId/crew" })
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
        {handoff.data ? (
          <PendingHandoff projectId={projectId} handoff={handoff.data} rows={rows} />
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
          toolbarActions={<AddCrewMember projectId={projectId} members={rows.map((r) => r.actor)} />}
        />
        {rows.length === 0 && <p className="p-5 text-sm text-text-primary">No Crew yet</p>}
        <InvitedPeople projectId={projectId} />
        <Contributors projectId={projectId} />
        <CrewHistory projectId={projectId} />
      </>
    )
  }

  return <main className="p-5 pt-8 lg:p-page">{content}</main>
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
      <Input aria-label="Role" placeholder="member" value={role} onChange={(e) => setRole(e.target.value)} className="w-36" />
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
 * The pending lead-handoff ceremony (WL-REQ-1605): from → to, the steps
 * already recorded, whoever is still missing, and the step the signed-in
 * person can take. Consent is taken here and nowhere else: the server refuses
 * a token.
 */
function PendingHandoff({ projectId, handoff, rows }: { projectId: string; handoff: Handoff; rows: Row[] }) {
  const me = useMe().id
  const cancel = useCancelLeadHandoff(projectId)
  const step = useHandoffStep(projectId)
  const from = nameOf(rows, handoff.from ?? "")
  const to = nameOf(rows, handoff.to ?? "")
  const done = [
    handoff.outgoing_accepted_at && `${from} accepted`,
    handoff.incoming_accepted_at && `${to} accepted`,
    handoff.editor_authorized_by && `Editor ${handoff.editor_authorized_by} authorized`,
    handoff.science_lead_authorized_by && `Science lead ${handoff.science_lead_authorized_by} authorized`,
  ].filter(Boolean)
  const missing = [!handoff.outgoing_accepted_at && from, !handoff.incoming_accepted_at && to].filter(Boolean)
  const mayAccept =
    (me === handoff.from && !handoff.outgoing_accepted_at) || (me === handoff.to && !handoff.incoming_accepted_at)
  const roles = rows.find((r) => r.actor === me)?.roles.split(", ") ?? []
  const mayStandIn =
    !handoff.outgoing_accepted_at &&
    me !== handoff.from &&
    me !== handoff.to &&
    me !== handoff.editor_authorized_by &&
    me !== handoff.science_lead_authorized_by &&
    ((roles.includes("editor") && !handoff.editor_authorized_by) ||
      (roles.includes("science-lead") && !handoff.science_lead_authorized_by))
  const error = step.error ?? cancel.error
  return (
    <section aria-label="Pending lead handoff" className="mb-5 rounded-card bg-surface p-5 text-sm text-text-primary">
      <p className="font-medium">
        Lead handoff pending: {from} → {to}
      </p>
      <p className="mt-1.5">{done.length ? done.join(", ") : "No acceptances recorded yet"}</p>
      <p className="mt-1.5">
        The lead moves once {missing.join(" and ")} {missing.length === 1 ? "accepts" : "accept"} here.
        {!handoff.outgoing_accepted_at &&
          ` If ${from} cannot, an editor and a science lead on this Crew can stand in together.`}
      </p>
      <div className="mt-2.5 flex flex-wrap items-center gap-2.5">
        {mayAccept && (
          <Button size="sm" disabled={step.isPending} onClick={() => step.mutate("accept")}>
            {me === handoff.from ? `Hand the lead to ${to}` : "Take over the lead"}
          </Button>
        )}
        {mayStandIn && (
          <Button size="sm" disabled={step.isPending} onClick={() => step.mutate("authorize")}>
            Stand in for {from}
          </Button>
        )}
        <Button size="sm" variant="outline" disabled={cancel.isPending} onClick={() => cancel.mutate()}>
          Cancel handoff
        </Button>
        {error && (
          <span role="alert" className="text-destructive">
            {error.message}
          </span>
        )}
      </div>
    </section>
  )
}

/** People who will join the Crew once they can sign in; they own no work and decide nothing until then */
function InvitedPeople({ projectId }: { projectId: string }) {
  const invited = useCrewInvitations(projectId).data ?? []
  if (invited.length === 0) return null
  return (
    <section aria-label="Invited" className="mt-5 rounded-card bg-surface p-5 text-sm text-text-primary">
      <h2 className="font-medium">Invited, not on the Crew yet</h2>
      <ul className="mt-1.5">
        {invited.map((i) => (
          <li key={i.id}>
            {i.display_name} ({i.role})
          </li>
        ))}
      </ul>
    </section>
  )
}

/** Everyone who was ever given a task here: derived from the task history, never edited */
function Contributors({ projectId }: { projectId: string }) {
  const contributors = useContributors(projectId)
  if (contributors.isPending) return null
  return (
    <section aria-label="Contributors" className="mt-5 rounded-card bg-surface p-5 text-sm text-text-primary">
      <h2 className="font-medium">Contributors</h2>
      {contributors.isError ? (
        <LoadError message="Couldn't load the contributors." onRetry={() => void contributors.refetch()} />
      ) : contributors.data.length === 0 ? (
        <p className="mt-1.5">Nobody has been given a task yet</p>
      ) : (
        <ul className="mt-1.5">
          {contributors.data.map((c) => (
            <li key={c.actor}>
              {c.display_name || c.actor}, {c.tasks} {c.tasks === 1 ? "task" : "tasks"}
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

/** Who joined, left, was invited and led, newest first; the server writes the sentences */
function CrewHistory({ projectId }: { projectId: string }) {
  const history = useCrewHistory(projectId)
  if (history.isPending) return null
  return (
    <section aria-label="Crew history" className="mt-5 rounded-card bg-surface p-5 text-sm text-text-primary">
      <h2 className="font-medium">Crew history</h2>
      {history.isError ? (
        <LoadError message="Couldn't load the Crew's history." onRetry={() => void history.refetch()} />
      ) : (
        <ul className="mt-1.5">
          {history.data.map((h, i) => (
            <li key={i}>
              {h.at?.slice(0, 10)} {h.text}
            </li>
          ))}
        </ul>
      )}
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
