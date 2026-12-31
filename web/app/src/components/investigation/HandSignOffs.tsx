import { useId, useRef, useState } from "react"
import { toast } from "sonner"
import { type Approval, useAddSignOff, useApprovals } from "@/api/approvals"
import { useProject, whenThrough } from "@/api/queries"
import { useProjectStage } from "@/api/stage"
import { WithdrawSignOff } from "@/components/approval/WithdrawSignOff"
import { waitsFor } from "@/components/approval/words"
import { Button } from "@/components/ui/button"
import { AppLink } from "@/components/view/app-link"
import { StateChip } from "@/components/view/chip"
import { KeepRefusals } from "@/components/view/kept-refusal"
import { Section } from "@/components/view/page"
import { Row, RowList } from "@/components/view/row-list"
import { type FreeFocus, watchFocus } from "@/lib/focus"
import { type PublishGate, isInvestigation, laneName } from "@/lib/signoffs"
import { Moment } from "./Moment"
import { More } from "./More"
import { ActForm, Choices, PersonField, SelectField, TextField } from "./fields"
import { useWho } from "./people"

/**
 * The sign-offs of an investigation's deliverables that somebody added beside
 * the review flow's (WL-REQ-1607): those not given yet, which hold up
 * publishing and can be withdrawn, and a form for one more. It shows only when
 * there is one, or for someone who may add one.
 */
export function HandSignOffs({ projectId }: { projectId: string }) {
  const investigation = isInvestigation(useProject(projectId).data)
  const gates = useProjectStage(projectId, investigation).data?.deliverables ?? []
  return investigation && gates.some((g) => g.add_sign_off) ? <AddedByHand projectId={projectId} gates={gates} /> : null
}

function AddedByHand({ projectId, gates }: { projectId: string; gates: PublishGate[] }) {
  const approvals = useApprovals({ project: projectId, entity_kind: "deliverable", state: "all" })
  const unread = approvals.isError && !approvals.data
  const rows = (approvals.data ?? []).filter((a) => a.withdraw)
  const open = gates.filter((g) => g.add_sign_off?.allowed)
  const box = useRef<HTMLDivElement>(null)
  const adding = useRef<HTMLDetailsElement>(null)
  // A new form after each sign-off, so nothing of the last one stays in it
  const [round, setRound] = useState(0)
  const settle = (free: FreeFocus = () => true) => requestAnimationFrame(() => free() && box.current?.focus())

  if (!rows.length && !open.length && !unread) return null
  return (
    <div ref={box} tabIndex={-1} className="outline-none">
      <Section title="Sign-offs added by hand" count={rows.length || undefined}>
        <p className="max-w-prose text-text-primary/75">
          Beside the sign-offs the review flow asks for, one more can be added by hand. The deliverable cannot be published before that one is given too.
        </p>
        {unread ? <p>The sign-offs added by hand could not be read. Reload the page to see them.</p> : null}
        <KeepRefusals>
          {rows.length ? (
            <RowList label="Sign-offs added by hand">
              {rows.map((a) => (
                <Row key={a.id} side={<WithdrawSignOff approval={a} onWithdrawn={settle} />}>
                  <Added approval={a} />
                </Row>
              ))}
            </RowList>
          ) : null}
        </KeepRefusals>
        {open.length ? (
          <More ref={adding} title="Add a sign-off">
            <AddSignOff
              key={round}
              gates={open}
              onDone={(free) => {
                if (adding.current) adding.current.open = false
                setRound(round + 1)
                settle(free)
              }}
            />
          </More>
        ) : null}
      </Section>
    </div>
  )
}

function Added({ approval: a }: { approval: Approval }) {
  const who = useWho()
  return (
    <>
      <p className="flex flex-wrap items-center gap-x-2 gap-y-1 wrap-anywhere">
        <AppLink href={`/approvals/${a.id}`} className="font-medium">
          {a.title}: {laneName(a.lane) || "sign-off without a name"}
        </AppLink>
        <StateChip state={a.state ?? ""} />
      </p>
      <p className="text-text-primary/75">
        {waitsFor(a) ? `Asked of ${waitsFor(a)}. ` : ""}
        Added{a.created_by ? ` by ${who(a.created_by)}` : ""}, <Moment value={a.created_at} />
      </p>
    </>
  )
}

/** One more sign-off: on which deliverable, of a role or a person, and what it is called */
function AddSignOff({ gates, onDone }: { gates: PublishGate[]; onDone: (free: FreeFocus) => void }) {
  const add = useAddSignOff()
  const [deliverable, setDeliverable] = useState(gates.length === 1 ? (gates[0].deliverable ?? "") : "")
  const [name, setName] = useState("")
  const [of, setOf] = useState("role")
  const [role, setRole] = useState("")
  const [person, setPerson] = useState("")
  const [checked, setChecked] = useState(false)
  const rolesId = useId()
  const roles = gates[0].flow_roles ?? []
  const typed = role.trim()
  const missing = {
    deliverable: deliverable ? undefined : "Pick the deliverable.",
    name: name.trim() ? undefined : "Give the sign-off a name.",
    role: of !== "role" || typed ? undefined : "Name the role.",
    person: of !== "person" || person ? undefined : "Pick the person.",
  }
  const error = (field: keyof typeof missing) => (checked ? missing[field] : undefined)

  function send() {
    setChecked(true)
    if (Object.values(missing).some(Boolean)) return
    const title = gates.find((g) => g.deliverable === deliverable)?.name
    const free = watchFocus()
    return whenThrough(add.mutateAsync({ deliverable, name: name.trim(), ...(of === "role" ? { role: typed } : { actor: person }) }), () => {
      toast.success(`${title} now also waits for the sign-off “${name.trim()}”`)
      onDone(free)
    })
  }

  return (
    <ActForm label="Add a sign-off" submit="Add the sign-off" pending={add.isPending} onSubmit={send}>
      <SelectField
        label="Deliverable"
        placeholder="Pick a deliverable"
        value={deliverable}
        onChange={setDeliverable}
        options={gates.map((g) => ({ value: g.deliverable ?? "", label: g.name ?? "" }))}
        error={error("deliverable")}
      />
      <TextField label="Name" hint="What it is about, in a word or two. For example: legal." value={name} onChange={setName} error={error("name")} />
      <Choices
        legend="Who has to give it?"
        value={of}
        onChange={setOf}
        options={[
          { value: "role", label: "Someone in a role", detail: "Anyone who has the role can give it." },
          { value: "person", label: "One person", detail: "Only that person can give it." },
        ]}
      />
      {of === "role" ? (
        <div className="flex min-w-0 flex-col gap-2">
          <TextField label="Role" value={role} onChange={setRole} error={error("role")} />
          {roles.length ? (
            <div role="group" aria-labelledby={rolesId} className="flex flex-wrap items-center gap-1.5 text-13">
              <span id={rolesId} className="text-text-primary/75">
                Roles this project's review flow already uses:
              </span>
              {roles.map((r) => (
                <Button key={r} type="button" variant="outline" size="xs" aria-pressed={typed === r} onClick={() => setRole(r)}>
                  {r}
                </Button>
              ))}
            </div>
          ) : null}
          {typed && !roles.includes(typed) ? (
            <p role="status" className="text-13 text-text-primary/75">
              The review flow does not use a role called “{typed}”. Check the spelling: if nobody has this role, nobody can give the sign-off.
            </p>
          ) : null}
        </div>
      ) : (
        <PersonField label="Person" value={person} onChange={setPerson} error={error("person")} />
      )}
    </ActForm>
  )
}
