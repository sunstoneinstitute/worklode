import { type ReactNode, type Ref, useId, useRef, useState } from "react"
import { Link } from "@tanstack/react-router"
import { perform, useCandidate } from "@/api/intake"
import { useDeliverables } from "@/api/planning"
import { useCloseProject, useEnterStage, useProjectStage, useSubmitters } from "@/api/stage"
import { useMe, useProjectCrew } from "@/api/queries"
import { problemOf } from "@/components/view/act-problem"
import { RefLink, linkClass } from "@/components/view/app-link"
import { Refused } from "@/components/view/kept-refusal"
import { Disclosure, Empty, QueryPart, Section } from "@/components/view/page"
import { TwoStepButton } from "@/components/view/two-step-button"
import { useHashTarget } from "@/hooks/use-hash-target"
import { type FreeFocus } from "@/lib/focus"
import { type WayStage, stageLabel } from "@/lib/investigation"
import { PROJECT_STAGES, type ProjectStage, liveOf, opensIn, waitsForMe } from "@/lib/signoffs"
import { DeliverablePath } from "./DeliverablePath"
import { Quote } from "./DossierSignOffs"
import { Moment } from "./Moment"
import { More } from "./More"
import { NextStep, type NextStepHandle } from "./NextStep"
import { StagePath } from "./StagePath"
import { ActForm, SelectField, TextArea } from "./fields"
import { useNames } from "./people"

/** Which of the seven stages an investigation is in, on top of its Overview */
export function ProjectStages({ projectId }: { projectId: string }) {
  const stage = useProjectStage(projectId).data
  return stage ? <StagePath current={(stage.stage || "editorial") as WayStage} finished={!!stage.closed_at || !stage.stage} /> : null
}

/**
 * An investigation's way to publication, on its Overview (WL-REQ-1602): what
 * the lead confirms next, and each deliverable with its versions and
 * sign-offs. An engineering project has none of it.
 */
export function ProjectPath({ projectId }: { projectId: string }) {
  const stage = useProjectStage(projectId)
  return (
    <QueryPart query={stage} noun="where this project stands">
      {(data) => <Standing projectId={projectId} stage={data} />}
    </QueryPart>
  )
}

function Standing({ projectId, stage }: { projectId: string; stage: ProjectStage }) {
  const me = useMe().id
  const name = useNames()
  const next = useRef<NextStepHandle>(null)
  const crew = useProjectCrew(projectId)
  const reported = useDeliverables(projectId)
  const gates = stage.deliverables ?? []
  const closed = !!stage.closed_at
  const onCrew = !!crew.data?.some((m) => m.actor === me)
  // The Deliverables page links to a card by its id
  useHashTarget(reported.isFetched)
  return (
    <div className="flex min-w-0 flex-col gap-6 text-sm text-text-primary">
      <StageNext ref={next} projectId={projectId} stage={stage} onDone={(free) => next.current?.focus(free)} />
      <Section title="What the project delivers" count={gates.length}>
        {crew.data && !onCrew && !closed && gates.length ? (
          <p className="text-text-primary/75">
            Only the Crew submits versions.{" "}
            <Link to="/projects/$projectId/crew" params={{ projectId }} className={linkClass}>
              See who is on the Crew
            </Link>{" "}
            and ask {stage.lead ? name(stage.lead) : "one of them"} to add you.
          </p>
        ) : null}
        {gates.length ? (
          <ol className="flex flex-col gap-3">
            {gates.map((gate) => (
              <DeliverablePath
                key={gate.deliverable}
                gate={gate}
                gates={gates}
                live={liveOf(reported.data?.deliverables.find((d) => d.id === gate.deliverable))}
                opens={opensIn(gate, stage)}
                onCrew={onCrew}
                closed={closed}
              />
            ))}
          </ol>
        ) : (
          <Empty>This project has no deliverables yet.</Empty>
        )}
      </Section>
      <Story stage={stage} />
    </div>
  )
}

interface StageProps {
  projectId: string
  stage: ProjectStage
  onDone: (free: FreeFocus) => void
}

/** What the project waits for, and the lead's confirm, go back and close */
function StageNext({ projectId, stage, onDone, ref }: StageProps & { ref: Ref<NextStepHandle> }) {
  const me = useMe()
  const name = useNames()
  const lead = stage.lead ?? ""
  // The deputy holds the lead's authority whenever the lead does not act
  const leads = !!me.id && (lead === me.id || stage.deputy === me.id)
  const unfinished = stage.unfinished ?? []
  const here = stage.stage ?? ""
  const next = stage.next ?? ""
  const enter = useEnterStage(projectId)
  // Kept here: somebody else's act can take a form off the page and bring it back
  const onward = useReason(here)
  const back = useReason(here)
  const closing = useReason(here)
  // A move that was refused is said beside its button while that is there
  const tried = (enter.isError && enter.variables.stage) || undefined
  const said = leads && (tried === next ? !stage.next_blocked : !!tried && PROJECT_STAGES.indexOf(tried) < PROJECT_STAGES.indexOf(here))
  // It is no news to the reader who moved it
  const props = { projectId, stage, onDone, enter, moved: enter.variables?.stage !== here || enter.isError }

  if (stage.closed_at) {
    return (
      <NextStep ref={ref} title="Nothing: this project is closed">
        <p>
          {stage.closed_by ? `${name(stage.closed_by)} closed it` : "It was closed"}, <Moment value={stage.closed_at} />. Everything in it stays here to read. Only tasks that were still open can be finished or dropped.
        </p>
      </NextStep>
    )
  }

  let title: string
  let body: ReactNode
  if (!here) {
    title = leads ? "Start Research" : `${lead ? name(lead) : "The lead"} starts Research`
    body = (
      <>
        <p>The idea was approved, and the project has its Crew, its dates and its deliverables. Research begins when the lead says so.</p>
        {unfinished.length ? <Unfinished items={unfinished} /> : null}
      </>
    )
  } else if (next) {
    title = unfinished.length ? `Finish ${stageLabel(here)}` : stage.next_blocked ? `Publish everything before ${stageLabel(next)}` : leads ? `Move on to ${stageLabel(next)}` : `${lead ? name(lead) : "The lead"} can move the project on to ${stageLabel(next)}`
    body = (
      <>
        {unfinished.length ? <Unfinished items={unfinished} /> : <p>Every sign-off and task of {stageLabel(here)} is done.</p>}
        {stage.next_blocked ? (
          <p>
            <span className="font-medium">Before {stageLabel(next)}:</span> {stage.next_blocked}
          </p>
        ) : null}
      </>
    )
  } else if (stage.close_blocked) {
    title = "Publish everything, then close the project"
    body = <p>{stage.close_blocked}</p>
  } else {
    title = leads ? "Everything is published: close the project" : `Everything is published: ${lead ? name(lead) : "the lead"} can close the project`
    body = unfinished.length ? <Unfinished items={unfinished} /> : <p>Every deliverable is live with all its sign-offs.</p>
  }

  return (
    <NextStep ref={ref} title={title} refusalWords={(error) => (error === enter.error ? null : undefined)} mine={leads && ((!!next && !unfinished.length && !stage.next_blocked) || (!!here && !next && !stage.close_blocked))}>
      {!tried || said ? null : tried === here ? (
        <p role="alert">
          {problemOf(enter.error!) === "unknown"
            ? `The connection failed for a moment, but it was saved: the project is in ${stageLabel(here)} now.`
            : `Someone else moved the project to ${stageLabel(here)} while you had this open.`}
        </p>
      ) : (
        <Refused error={enter.error} />
      )}
      {body}
      <CarriedOver stage={stage} />
      <WaitingForYou stage={stage} />
      {lead ? null : (
        <p>
          This project has no lead.{" "}
          <Link to="/projects/$projectId/crew" params={{ projectId }} className={linkClass}>
            Add one on the Crew page
          </Link>
          . Until then {stage.deputy ? `only its deputy, ${name(stage.deputy)},` : "nobody"} can move it on.
        </p>
      )}
      {leads ? (
        <>
          {next ? stage.next_blocked ? null : <MoveOn {...props} reason={onward} /> : stage.close_blocked ? null : <Close {...props} reason={closing} />}
          {PROJECT_STAGES.indexOf(here) > 0 ? <GoBack {...props} reason={back} /> : null}
        </>
      ) : (
        lead && (
          <p className="text-text-primary/75">
            Only the project lead, {name(lead)}
            {stage.deputy ? `, and the deputy, ${name(stage.deputy)}, move` : ", moves"} the project from stage to stage.
          </p>
        )
      )}
    </NextStep>
  )
}

function Unfinished({ items }: { items: string[] }) {
  return (
    <div className="flex flex-col gap-1.5">
      <p>Not finished yet:</p>
      <ul className="flex list-disc flex-col gap-1 pl-5">
        {items.map((item) => (
          <li key={item}>{item}</li>
        ))}
      </ul>
    </div>
  )
}

/** Deliverables and tasks that an earlier stage left unfinished */
function CarriedOver({ stage }: { stage: ProjectStage }) {
  const id = useId()
  // An open task is named above already, with its title
  const named = (ref: string) => stage.unfinished?.some((u) => u.split(/[\s:]/).includes(ref))
  const carried = (stage.carryover ?? []).filter((ref) => !named(ref))
  if (!carried.length) return null
  return (
    <div className="flex flex-col gap-1.5">
      <p id={id}>Still open from an earlier stage:</p>
      <ul aria-labelledby={id} className="flex list-disc flex-col gap-1 pl-5">
        {carried.map((ref) => {
          const deliverable = stage.deliverables?.find((g) => g.deliverable === ref)
          return (
            <li key={ref}>
              {deliverable ? (
                <a href={`#deliverable-${ref}`} className={linkClass}>
                  {deliverable.name}
                </a>
              ) : (
                <RefLink refId={ref} />
              )}
            </li>
          )
        })}
      </ul>
    </div>
  )
}

const ACT_WORDS: Record<string, (deliverable: string) => string> = {
  question: (d) => `Say whether the approval of the ${d} still holds`,
  note: (d) => `Say what a change means for the ${d}`,
  "sign-off": (d) => `Sign off the ${d}`,
}

/** The reader's own open sign-offs, notes and questions, by deliverable */
function WaitingForYou({ stage }: { stage: ProjectStage }) {
  const me = useMe()
  const gates = stage.deliverables ?? []
  // Nobody signs off their own version, so who submitted it has to be known
  const submitters = useSubmitters(gates)
  const mine = gates.map((gate, i) => ({ gate, act: submitters[i] === undefined ? "" : waitsForMe(gate, submitters[i], me) })).filter((x) => x.act)
  if (!mine.length) return null
  return (
    <div className="flex flex-col gap-1.5">
      <p className="font-medium">Waiting for you</p>
      <ul className="flex flex-col gap-1">
        {mine.map(({ gate, act }) => (
          <li key={gate.deliverable}>
            <a href={`#deliverable-${gate.deliverable}`} className={linkClass}>
              {ACT_WORDS[act]?.(gate.name?.toLowerCase() ?? "")}
            </a>
          </li>
        ))}
      </ul>
    </div>
  )
}

/** A reason being written, and the stage the project was in when it was */
function useReason(here: string) {
  const more = useRef<HTMLDetailsElement>(null)
  const [text, setText] = useState("")
  const [about, setAbout] = useState(here)
  const [checked, setChecked] = useState(false)
  return {
    more,
    text,
    sent: text.trim(),
    checked,
    /** The project has moved since */
    outdated: !!text.trim() && about !== here,
    write: (value: string) => {
      setText(value)
      setAbout(here)
    },
    check: () => setChecked(true),
    clear: () => {
      setText("")
      setChecked(false)
      if (more.current) more.current.open = false
    },
  }
}

type Reason = ReturnType<typeof useReason>
type MoveProps = StageProps & { enter: ReturnType<typeof useEnterStage>; moved: boolean; reason: Reason }

/** Said in a form whose text was written before somebody else moved the project */
function MovedMeanwhile({ stage, moved, reason }: MoveProps) {
  return moved && reason.outdated ? <p role="alert">The project moved to {stageLabel(stage.stage ?? "")} while you were writing. Check that this still holds.</p> : null
}

function MoveOn(props: MoveProps) {
  const { stage, onDone, enter, reason } = props
  const next = stage.next ?? ""
  if (!stage.needs_reason) {
    const label = stage.stage ? `Move on to ${stageLabel(next)}` : `Start ${stageLabel(next)}`
    return (
      <div>
        <TwoStepButton key={next} confirm={label} onConfirm={() => perform(enter, { stage: next }, onDone)}>
          {label}
        </TwoStepButton>
      </div>
    )
  }
  return (
    <More ref={reason.more} title={`Move on to ${stageLabel(next)} anyway`}>
      <ActForm
        label={`Move on to ${stageLabel(next)}`}
        submit={`Move on to ${stageLabel(next)}`}
        pending={enter.isPending}
        error={enter.variables?.stage === next ? enter.error : null}
        onSubmit={() => {
          reason.check()
          return reason.sent ? perform(enter, { stage: next, notes: reason.sent }, onDone).then(reason.clear) : undefined
        }}
      >
        <TextArea
          label="Why does the project move on with work unfinished?"
          hint="Everyone on the project can read it."
          rows={2}
          value={reason.text}
          onChange={reason.write}
          error={reason.checked && !reason.sent ? "Write why the project moves on anyway." : undefined}
        />
        <MovedMeanwhile {...props} />
      </ActForm>
    </More>
  )
}

function GoBack(props: MoveProps) {
  const { stage, onDone, enter, reason } = props
  const earlier = PROJECT_STAGES.slice(0, PROJECT_STAGES.indexOf(stage.stage ?? ""))
  // While something is written, the stage it was written for; else the one before this one
  const [picked, setPicked] = useState("")
  const [proposed, setProposed] = useState(earlier.at(-1) ?? "")
  if (!reason.text && !picked && proposed !== earlier.at(-1)) setProposed(earlier.at(-1) ?? "")
  const to = [picked, proposed].find((s) => earlier.includes(s)) ?? earlier.at(-1) ?? ""
  return (
    <More ref={reason.more} title="Go back to an earlier stage">
      <ActForm
        label="Go back to an earlier stage"
        submit={`Go back to ${stageLabel(to)}`}
        pending={enter.isPending}
        error={enter.variables?.stage === to ? enter.error : null}
        onSubmit={() => {
          reason.check()
          if (!reason.sent) return
          return perform(enter, { stage: to, notes: reason.sent }, onDone).then(() => {
            reason.clear()
            setPicked("")
          })
        }}
      >
        <SelectField label="Stage" value={to} onChange={setPicked} options={earlier.map((s) => ({ value: s, label: stageLabel(s) }))} />
        <TextArea
          label="Why does the project go back?"
          hint="Versions and sign-offs stay as they are."
          rows={2}
          value={reason.text}
          onChange={reason.write}
          error={reason.checked && !reason.sent ? "Write why the project goes back." : undefined}
        />
        <MovedMeanwhile {...props} />
      </ActForm>
    </More>
  )
}

function Close({ projectId, stage, onDone, reason }: StageProps & { reason: Reason }) {
  const close = useCloseProject(projectId)
  const unfinished = (stage.unfinished ?? []).length
  const questions = (stage.deliverables ?? []).flatMap((g) => g.impact ?? []).length
  const explain = <p>Closing is for good: after it nothing in the project can change, not even its Crew. Everything stays readable.</p>
  if (!unfinished) {
    return (
      <>
        {explain}
        <div>
          <TwoStepButton confirm="Close this project for good" onConfirm={() => perform(close, "", onDone)}>
            Close the project
          </TwoStepButton>
        </div>
      </>
    )
  }
  return (
    <ActForm
      label="Close the project"
      submit="Close this project for good"
      pending={close.isPending}
      error={close.error}
      onSubmit={() => {
        reason.check()
        return reason.sent ? perform(close, reason.sent, onDone) : undefined
      }}
    >
      {explain}
      <TextArea
        label="What happens to the unfinished work?"
        hint={[
          unfinished > questions ? "Closing does not finish these tasks. Say whether they are dropped or go on somewhere else." : "",
          questions ? "Nobody can answer an open question once the project is closed. Say why it may stay open, or have it answered first." : "",
        ]
          .filter(Boolean)
          .join(" ")}
        rows={2}
        value={reason.text}
        onChange={reason.write}
        error={reason.checked && !reason.sent ? "Write what happens to the unfinished work." : undefined}
      />
    </ActForm>
  )
}

/** How the project got here: its stages with the reasons given, and the idea it came from */
function Story({ stage }: { stage: ProjectStage }) {
  const dossier = useCandidate(stage.seeded_by ?? "")
  const history = [...(stage.history ?? [])].reverse()
  return (
    <div>
      <Disclosure title="Stages so far" count={history.length}>
        {history.length ? (
          <ol className="flex flex-col gap-3">
            {history.map((h, i) => (
              <li key={i} className="flex flex-col gap-1.5">
                <p>
                  <span className="font-medium">{stageLabel(h.stage ?? "")}</span> started <Moment value={h.decided_at} />
                </p>
                {h.reason ? <Quote>{h.reason}</Quote> : null}
              </li>
            ))}
          </ol>
        ) : (
          <Empty>No stage has started yet.</Empty>
        )}
        {dossier.data?.idea?.id ? (
          <p>
            <Link to="/ideas/$ideaId/intake" params={{ ideaId: dossier.data.idea.id }} className={linkClass}>
              Read the idea this project came from
            </Link>
          </p>
        ) : null}
      </Disclosure>
    </div>
  )
}
