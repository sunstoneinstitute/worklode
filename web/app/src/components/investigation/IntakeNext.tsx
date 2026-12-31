import { Fragment, type ReactNode, type Ref, useEffect, useRef, useState } from "react"
import { Link } from "@tanstack/react-router"
import {
  perform,
  useAddLitmusTest,
  useAdopt,
  useAnswerGate1,
  useAnswerGate2,
  useMoveIdea,
  useSavePreResearch,
  useStartSelection,
  serverErrors,
} from "@/api/intake"
import { useCrew, useMe, usePreResearch, useProject, useProjects } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { linkClass } from "@/components/view/app-link"
import { TwoStepButton } from "@/components/view/two-step-button"
import { type FreeFocus } from "@/lib/focus"
import { type Candidate, EDITORIAL_LANES, type IntakeRefusal, adopterOf, canSignOff, decisionNote, holdsRole, sentBack, sentBackTitle, signersOf } from "@/lib/intake"
import { type LaunchProposal, type PlanErrors, checkPlan, list, oneOfRole, roleLabel, suggestKey, today } from "@/lib/investigation"
import { DossierSignOffs, Quote } from "./DossierSignOffs"
import { LaunchFields } from "./LaunchFields"
import { Moment } from "./Moment"
import { PROBLEM_TEXT } from "@/components/view/act-problem"
import { More } from "./More"
import { NextStep, type NextStepHandle } from "./NextStep"
import { ActForm, type Choice, Choices, PersonField, TextArea, TextField } from "./fields"
import { useNames } from "./people"

interface ActProps {
  candidate: Candidate
  onDone: (free: FreeFocus) => void
}

const taskOf = (c: Candidate) => c.task?.id ?? ""
const ideaOf = (c: Candidate) => c.idea?.id ?? ""
/** The question that waits for an answer; each one asked is a new form, without the last answer in it */
const openGate = (c: Candidate) => c.gates?.find((g) => !g.decided_at)?.id

/**
 * What a shared idea waits for, who acts, and the act itself (WL-REQ-1609).
 * Only the person who adopted the idea takes the acts of Selection; everyone
 * else reads who that is.
 */
export function IntakeNext({ candidate, onDone, ref }: ActProps & { ref?: Ref<NextStepHandle> }) {
  const { title, mine, body } = useStep({ candidate, onDone })
  // One heading for every step: it holds the focus after an act, while the step below it changes
  return (
    <NextStep ref={ref} mine={mine} title={title}>
      <Fragment key={candidate.step}>{body}</Fragment>
    </NextStep>
  )
}

function useStep(props: ActProps): { title: string; mine?: boolean; body: ReactNode } {
  const { candidate } = props
  const me = useMe()
  const name = useNames()
  const adopter = adopterOf(candidate)
  const mine = adopter !== "" && adopter === me.id

  /** One step of Selection: the act for the adopter, and for others who does it */
  const selection = (yours: string, theirs: string, explain: string, form: ReactNode) => ({
    mine,
    title: mine ? yours : `${name(adopter)} ${theirs}`,
    body: (
      <>
        <SentBack candidate={candidate} />
        <p>{explain}</p>
        {mine ? form : <p className="text-text-primary/75">Only {name(adopter)}, who adopted this idea, can do this.</p>}
        <WhoCanSign candidate={candidate} />
        <HandOver {...props} />
      </>
    ),
  })

  switch (candidate.step) {
    case "adopt":
      return { title: "Someone has to adopt this idea", body: <Adopt {...props} /> }
    case "start_selection":
      return selection(
        "Start Selection",
        "starts Selection",
        "Selection finds out whether the idea is worth a project: a litmus test, a first yes or no, a few days of pre-research, and then the decision to go on.",
        <StartSelection {...props} />,
      )
    case "litmus":
      return selection(
        "Add the litmus test result",
        "adds the litmus test result",
        "The litmus test asks whether the idea fits Sunstone: does it matter to people, is there something new to find out, and are we the ones to do it?",
        <LitmusForm {...props} />,
      )
    case "gate1":
      return selection(
        "Gate 1: is this idea worth a few days of pre-research?",
        "answers Gate 1: is this idea worth a few days of pre-research?",
        "The litmus test result is below. The answer decides whether anyone spends time on it.",
        <>
          <Gate1Form key={openGate(candidate)} {...props} />
          <More title="Add another litmus test">
            <LitmusForm {...props} />
          </More>
        </>,
      )
    case "pre_research":
      return selection(
        "Add what pre-research found",
        "adds what pre-research found",
        "Gate 1 said yes. Take a few days to see whether there is something here: what data exists, who has done this before, what looks surprising.",
        <PreResearchForm {...props} />,
      )
    case "gate2":
      return selection(
        "Gate 2: is this worth a full project?",
        "answers Gate 2: is this worth a full project?",
        "Pre-research is below. This is the last decision before an Editor and the Science Lead look at it.",
        <>
          <Gate2Form key={openGate(candidate)} {...props} />
          <MorePreResearch {...props} />
        </>,
      )
    case "sign_off":
      return { mine: canSignOff(candidate, me), title: "An Editor and the Science Lead each decide", body: <SignOffStep {...props} /> }
    case "refused": {
      const refusal = candidate.refusal ?? {}
      return { mine: holdsRole(me, refusal.role ?? ""), title: sentBackTitle(refusal), body: <SentBackStep {...props} refusal={refusal} /> }
    }
    default:
      return {
        title: candidate.phase === "promoted" ? "This idea is now a project" : "Nothing: this idea was stopped",
        body: <Finished candidate={candidate} />,
      }
  }
}

function Adopt({ candidate, onDone }: ActProps) {
  const me = useMe()
  const adopt = useAdopt()
  const start = useStartSelection(taskOf(candidate))
  // Everyone on the roster is a person
  const people = useCrew().data
  const byPerson = people?.some((p) => p.actor === candidate.idea?.author)
  const approver = ["editors", "science-leads"].find((g) => me.groups?.includes(g))
  return (
    <>
      <p>Whoever adopts it takes it through Selection: the litmus test, pre-research and the decision to make it a project. Without someone, nothing happens to it.</p>
      {approver ? (
        <p>You can sign this idea off as {oneOfRole(approver)} later, but not if you adopt it: two other people have to approve it.</p>
      ) : null}
      <WhoCanSign candidate={candidate} />
      {people && !byPerson ? <p>An agent wrote this pitch, so a person has to adopt it before Selection starts.</p> : null}
      <div className="flex flex-wrap items-center gap-2.5">
        <TwoStepButton confirm="Adopt this idea and take it through Selection" onConfirm={() => perform(adopt, { task: taskOf(candidate), assignee: me.id ?? "" }, onDone)}>
          Adopt this idea
        </TwoStepButton>
        {byPerson ? (
          <TwoStepButton variant="outline" confirm="Adopt this idea and start Selection now" onConfirm={() => perform(start, undefined, onDone)}>
            Start Selection
          </TwoStepButton>
        ) : null}
      </div>
      <HandOver candidate={candidate} onDone={onDone} />
    </>
  )
}

/**
 * Who can sign the idea off when it gets to Editorial Evaluation, from the
 * day it is shared: an idea that nobody can sign must not get there first.
 */
function WhoCanSign({ candidate }: { candidate: Candidate }) {
  const lanes = EDITORIAL_LANES.map((l) => ({ role: l.role, people: signersOf(candidate, l.lane) }))
  const everyone = new Set(candidate.signers?.flatMap((s) => (s.people ?? []).map((p) => p.actor)))
  const missing = lanes.filter((l) => !l.people.length)
  return (
    <div className="flex flex-col gap-1.5">
      <p className="font-medium">Who can sign it off later</p>
      <ul className="flex list-disc flex-col gap-1 pl-5">
        {lanes.map((l) => (
          <li key={l.role}>
            {roleLabel(l.role)}: {list(l.people, "or") || "nobody"}
          </li>
        ))}
      </ul>
      {missing.length ? (
        <p className={PROBLEM_TEXT}>
          As it stands, nobody can sign this idea off as {list(missing.map((l) => oneOfRole(l.role)))}. Ask an administrator to give someone else that role.
        </p>
      ) : everyone.size < 2 ? (
        <p className={PROBLEM_TEXT}>Two different people have to sign it off, and only one can. Ask an administrator to give someone else one of the two roles.</p>
      ) : null}
      <p className="text-text-primary/75">Whoever wrote the idea, adopts it or answers a gate on it cannot.</p>
    </div>
  )
}

/** Gives the idea to someone else. In Editorial Evaluation that is a change to the dossier. */
function HandOver({ candidate, onDone }: ActProps) {
  const me = useMe()
  const adopt = useAdopt()
  const [person, setPerson] = useState("")
  const [missing, setMissing] = useState(false)
  const adopter = adopterOf(candidate)
  // Only whoever adopted the idea, or an administrator, hands it over
  if (adopter && adopter !== me.id && !me.admin) return null
  return (
    <More title={adopter ? "Someone else should take it on" : "Ask someone else to take it on"}>
      <ActForm
        label="Give the idea to someone"
        submit="Give it to them"
        pending={adopt.isPending}
        onSubmit={() => {
          setMissing(!person)
          return person ? perform(adopt, { task: taskOf(candidate), assignee: person }, onDone) : undefined
        }}
      >
        <PersonField
          label="Person"
          hint={
            candidate.step === "sign_off"
              ? "This makes a new version of the dossier, and approvals already given stop counting."
              : "They take the idea through Selection, and cannot sign it off later."
          }
          value={person}
          except={[adopter]}
          onChange={(value) => {
            setPerson(value)
            setMissing(false)
          }}
          error={missing ? "Pick who takes the idea on." : undefined}
        />
      </ActForm>
    </More>
  )
}

function StartSelection({ candidate, onDone }: ActProps) {
  const start = useStartSelection(taskOf(candidate))
  return (
    <div>
      <TwoStepButton confirm="Start Selection" onConfirm={() => perform(start, undefined, onDone)}>
        Start Selection
      </TwoStepButton>
    </div>
  )
}

/** Text with one item per line, as a list without the empty lines */
function lines(text: string) {
  return text.split("\n").map((line) => line.replace(/^\s*[-*•]\s+/, "").trim()).filter(Boolean)
}

function LitmusForm({ candidate, onDone }: ActProps) {
  const add = useAddLitmusTest(ideaOf(candidate))
  const [date, setDate] = useState(today())
  const [summary, setSummary] = useState("")
  const [recommendations, setRecommendations] = useState("")
  const [checked, setChecked] = useState(false)
  return (
    <ActForm
      label="Litmus test result"
      submit="Add the result"
      pending={add.isPending}
      onSubmit={() => {
        setChecked(true)
        return summary.trim() && date ? perform(add, { date, summary: summary.trim(), recommendations: lines(recommendations) }, onDone) : undefined
      }}
    >
      <TextArea
        label="What did the test say?"
        hint="Two or three sentences are enough."
        value={summary}
        onChange={setSummary}
        error={checked && !summary.trim() ? "Write what the litmus test said." : undefined}
      />
      <TextArea label="Recommendations (optional)" hint="One on each line." rows={2} value={recommendations} onChange={setRecommendations} />
      <TextField className="max-w-60" label="Date of the test" type="date" value={date} onChange={setDate} error={checked && !date ? "Set the date of the test." : undefined} />
    </ActForm>
  )
}

const GATE1_CHOICES: Choice[] = [
  { value: "yes", label: "Yes", detail: "Accept the idea and take a few days for pre-research." },
  { value: "no", label: "No, not like this", detail: "It stays in Selection. Change the pitch or test it again, then answer once more." },
  { value: "unsure", label: "Not sure yet", detail: "It stays in Selection. Write down what you need to know, and come back." },
]

function Gate1Form({ candidate, onDone }: ActProps) {
  const answer = useAnswerGate1(taskOf(candidate))
  const [value, setValue] = useState("")
  const [notes, setNotes] = useState("")
  const [checked, setChecked] = useState(false)
  const before = candidate.gates?.filter((g) => g.group === "gate1" && g.decided_at).at(-1)
  return (
    <ActForm
      label="Gate 1"
      submit="Record the answer"
      pending={answer.isPending}
      onSubmit={() => {
        setChecked(true)
        return value ? perform(answer, { value, notes: notes.trim() }, onDone) : undefined
      }}
    >
      {before?.answer?.value && before.answer.value !== "yes" ? (
        <p className="text-text-primary/75">
          The last answer was “{GATE1_CHOICES.find((c) => c.value === before.answer?.value)?.label}”, <Moment value={before.decided_at} />.
          {before.answer.notes ? ` ${before.answer.notes}` : ""}
        </p>
      ) : null}
      <Choices legend="Your answer" options={GATE1_CHOICES} value={value} onChange={setValue} error={checked && !value ? "Pick one of the answers." : undefined} />
      <TextArea label="Why (optional)" hint="Everyone who opens this idea can read it." rows={2} value={notes} onChange={setNotes} />
    </ActForm>
  )
}

/** At Gate 2 there is a list already, and saving replaces it: the form starts from what is there */
function MorePreResearch(props: ActProps) {
  const found = usePreResearch(ideaOf(props.candidate), props.candidate.revision)
  // Any change to the dossier reads them again, and what is written here replaces them all
  const wait =
    found.isError && !found.data
      ? "The findings could not be read. Try again under Pre-research below, then save."
      : !found.data || found.isPlaceholderData
        ? "The findings are being read again. You can save once they are on screen."
        : ""
  return (
    <More title="Add to the pre-research" gone={found.data ? "" : wait}>
      <PreResearchForm {...props} before={found.data?.findings ?? []} paused={wait} />
    </More>
  )
}

function PreResearchForm({ candidate, onDone, before, paused = "" }: ActProps & { before?: string[]; paused?: string }) {
  const save = useSavePreResearch(ideaOf(candidate))
  const stored = before?.join("\n") ?? ""
  // The list that is there, until something is written over it
  const [typed, setTyped] = useState<{ text: string; over: string }>()
  const [checked, setChecked] = useState(false)
  const findings = typed?.text ?? stored
  const found = lines(findings)
  const moved = !!typed && !paused && !save.isPending && typed.over !== stored && found.join("\n") !== stored
  const [restarts, setRestarts] = useState(0)
  const box = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (restarts) box.current?.querySelector("textarea")?.focus()
  }, [restarts])
  return (
    <ActForm
      label="Pre-research"
      submit={before ? "Save the findings" : "Add the findings"}
      pending={save.isPending}
      paused={paused}
      onSubmit={() => {
        setChecked(true)
        return found.length ? perform(save, { date: today(), findings: found }, onDone) : undefined
      }}
    >
      {moved ? (
        <div role="alert" className="flex flex-col items-start gap-2.5">
          <p className="font-medium">The findings were changed while you were writing. The new list is below, under Pre-research. Saving yours replaces it.</p>
          <Button
            type="button"
            variant="outline"
            className="px-4"
            onClick={() => {
              setTyped(undefined)
              setRestarts(restarts + 1)
            }}
          >
            Start from the new list instead
          </Button>
        </div>
      ) : null}
      <div ref={box}>
        <TextArea
          // A new field: nothing is written in it yet
          key={restarts}
          label="What did you find?"
          hint={
            before
              ? "One finding on each line. Add new ones, or correct what is there."
              : (candidate.round ?? 1) > 1
                ? "One finding on each line. This replaces the list from the last round."
                : "One finding on each line. Add links to data and reports under Sources below."
          }
          rows={5}
          value={findings}
          onChange={(text) => setTyped({ text, over: typed?.over ?? stored })}
          error={checked && !found.length ? "Write down at least one finding, even if it is that there is nothing to find." : undefined}
        />
      </div>
    </ActForm>
  )
}

const GATE2_CHOICES: Choice[] = [
  { value: "accept", label: "Yes, make it a project", detail: "An Editor and the Science Lead decide next." },
  { value: "narrow", label: "Yes, with a narrower question", detail: "Write the narrower question. An Editor and the Science Lead decide next." },
  { value: "park", label: "Not now", detail: "It waits here. You can answer again at any time." },
  { value: "stop", label: "No, stop here", detail: "The idea ends for good. What was found is kept to read." },
]

function Gate2Form({ candidate, onDone }: ActProps) {
  const answer = useAnswerGate2(taskOf(candidate))
  const projects = useProjects()
  const taken = (projects.data ?? []).map((p) => p.key ?? "")
  const [picked, setPicked] = useState("")
  const [notes, setNotes] = useState("")
  const [checked, setChecked] = useState(false)
  // Started from the last plan of this idea when there is one
  const [edited, setEdited] = useState<LaunchProposal>()
  const title = candidate.idea?.title ?? ""
  const plan: LaunchProposal = edited ?? {
    key: suggestKey(title, taken),
    name: title,
    lead: adopterOf(candidate),
    crew: [],
    ...candidate.idea?.proposal,
  }
  const goes = picked === "accept" || picked === "narrow"
  const errors: PlanErrors = checked && goes ? { ...serverErrors(answer.error), ...checkPlan(plan, taken) } : {}
  const notesMissing = picked === "narrow" && !notes.trim()
  return (
    <ActForm
      label="Gate 2"
      submit={goes ? "Send to Editorial Evaluation" : picked === "stop" ? "Stop this idea for good" : "Record the answer"}
      pending={answer.isPending}
      onSubmit={() => {
        setChecked(true)
        if (!picked || notesMissing || (goes && Object.keys(checkPlan(plan, taken)).length)) return
        return perform(answer, { picked, notes: notes.trim(), ...(goes ? { proposal: plan } : {}) }, onDone)
      }}
    >
      <Choices legend="Your answer" options={GATE2_CHOICES} value={picked} onChange={setPicked} error={checked && !picked ? "Pick one of the answers." : undefined} />
      <TextArea
        label={picked === "narrow" ? "The narrower question" : "Why (optional)"}
        hint={picked === "narrow" ? "The one question the project will answer." : "Everyone who opens this idea can read it."}
        rows={2}
        value={notes}
        onChange={setNotes}
        error={checked && notesMissing ? "Write the question the project will answer." : undefined}
      />
      {goes ? <LaunchFields plan={plan} onChange={setEdited} errors={errors} /> : null}
    </ActForm>
  )
}

function SignOffStep({ candidate, onDone }: ActProps) {
  const plan = candidate.idea?.proposal
  return (
    <>
      <p>
        Both read this dossier as it stands now. When both approve the same version, the project {plan?.name ? `“${plan.name}”` : ""} starts at once, with its Crew, its dates and
        everything it has to deliver. If one sends it back, that role says what happens next: another round of Selection, a pause, or the end.
      </p>
      <DossierSignOffs candidate={candidate} onDecided={onDone} />
      <HandOver candidate={candidate} onDone={onDone} />
    </>
  )
}

/** Who sent the idea back to Selection, and why */
function SentBack({ candidate }: { candidate: Candidate }) {
  const name = useNames()
  const back = sentBack(candidate)
  if (!back) return null
  return (
    <div className="flex flex-col gap-2 rounded-card bg-secondary p-4">
      <p>
        {name(back.resolving_actor ?? "")} ({roleLabel(back.required_role ?? "")}) sent this idea back, <Moment value={back.resolved_at} />. It needs a new litmus test and new
        pre-research before it can be decided again.
      </p>
      {decisionNote(back) ? <Quote>{decisionNote(back)}</Quote> : null}
    </div>
  )
}

/**
 * An Editor or the Science Lead sent the idea back. Whoever holds that role now
 * says what happens next, also when somebody else sent it back; until then
 * nobody can answer a gate or sign it off.
 */
function SentBackStep({ candidate, refusal, onDone }: ActProps & { refusal: IntakeRefusal }) {
  const me = useMe()
  const name = useNames()
  const role = refusal.role ?? ""
  return (
    <>
      <div className="flex flex-col gap-2 rounded-card bg-secondary p-4">
        <p>
          {name(refusal.by ?? "")} ({roleLabel(role)}) sent it back, <Moment value={refusal.at} />.
        </p>
        {refusal.reason ? <Quote>{refusal.reason}</Quote> : null}
        {refusal.parked ? (
          <>
            <p>
              {name(refusal.parked.by ?? "")} parked it, <Moment value={refusal.parked.at} />.
            </p>
            <Quote>{refusal.parked.reason ?? ""}</Quote>
          </>
        ) : null}
      </div>
      {holdsRole(me, role) ? (
        <NextMove candidate={candidate} parked={!!refusal.parked} onDone={onDone} />
      ) : (
        <p>
          It can go through Selection again, wait, or end here. That is up to {oneOfRole(role)}. Nobody can answer a gate or sign the idea off before that.
        </p>
      )}
      {adopterOf(candidate) === me.id ? (
        <p>You adopted it, so you take it through Selection again if {oneOfRole(role)} asks for that. Until then you can still change the project plan.</p>
      ) : null}
      <WhoCanSign candidate={candidate} />
      <HandOver candidate={candidate} onDone={onDone} />
    </>
  )
}

/** What each answer does, the words on its button, and the reason it needs */
const MOVES = {
  selection: { submit: "Start another round of Selection", ask: "", missing: "" },
  park: { submit: "Park this idea", ask: "Why is it parked?", missing: "Write why it is parked." },
  close: { submit: "Close this idea for good", ask: "Why does it end here?", missing: "Write why the idea ends here." },
}

function NextMove({ candidate, parked, onDone }: ActProps & { parked: boolean }) {
  const answer = useMoveIdea(taskOf(candidate))
  const name = useNames()
  const [move, setMove] = useState<keyof typeof MOVES | "">("")
  const [reason, setReason] = useState("")
  const [checked, setChecked] = useState(false)
  const words = move ? MOVES[move] : undefined
  const missing = !!words?.ask && !reason.trim()
  return (
    <ActForm
      label="What happens to this idea"
      submit={words?.submit ?? "Record the answer"}
      pending={answer.isPending}
      onSubmit={() => {
        setChecked(true)
        if (!move || missing) return
        return perform(answer, { move, reason: reason.trim() }, onDone).then(() => {
          setMove("")
          setReason("")
          setChecked(false)
        })
      }}
    >
      <Choices
        legend="Your answer"
        options={[
          {
            value: "selection",
            label: "Have it revised",
            detail: `${name(adopterOf(candidate))} takes it through Selection again, with a new litmus test and new pre-research. Both sign-offs are then asked for again.`,
          },
          parked
            ? { value: "park", label: "Keep it parked for another reason", detail: "It keeps waiting here. The new reason replaces the one above." }
            : { value: "park", label: "Park it", detail: "It waits here. It can be revised or closed at any time." },
          { value: "close", label: "Close it for good", detail: "The idea ends here. What was found is kept to read." },
        ]}
        value={move}
        onChange={(value) => {
          setMove(value as keyof typeof MOVES)
          setChecked(false)
        }}
        error={checked && !move ? "Pick one of the answers." : undefined}
      />
      {words?.ask ? (
        <TextArea
          label={words.ask}
          hint="Everyone who opens this idea can read it."
          rows={2}
          value={reason}
          onChange={setReason}
          error={checked && missing ? words.missing : serverErrors(answer.error).reason}
        />
      ) : null}
    </ActForm>
  )
}

function Finished({ candidate }: { candidate: Candidate }) {
  const name = useNames()
  const { ended } = candidate
  const atGate2 = candidate.gates?.at(-1)?.answer?.picked?.[0] === "stop"
  if (candidate.phase === "promoted") {
    return (
      <>
        <p>Both approvals came in and the project started. The dossier is kept as it was approved, and can no longer change.</p>
        <ProjectLink id={candidate.promoted_to ?? ""} />
      </>
    )
  }
  return (
    <>
      <p>
        {ended ? (
          <>
            {ended.by ? name(ended.by) : "Someone"} {atGate2 ? "stopped it at Gate 2" : "closed it after Editorial Evaluation sent it back"}, <Moment value={ended.at} />
            {ended.reason ? ":" : ". No reason was written down."}
          </>
        ) : null}
      </p>
      {ended?.reason ? <Quote>{ended.reason}</Quote> : null}
      <p>What was found is kept here to read, and can no longer change.</p>
      <p>
        <Link to="/ideas/new" className={linkClass}>
          Write a new idea
        </Link>{" "}
        if the question comes up again.
      </p>
    </>
  )
}

function ProjectLink({ id }: { id: string }) {
  const project = useProject(id)
  return (
    <p>
      <Link to="/projects/$projectId" params={{ projectId: id }} className={`font-medium ${linkClass}`}>
        Open the project{project.data?.name ? ` “${project.data.name}”` : ""}
      </Link>
    </p>
  )
}
