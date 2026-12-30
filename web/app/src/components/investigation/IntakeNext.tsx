import { type ReactNode, type Ref, useState } from "react"
import { Link } from "@tanstack/react-router"
import {
  useAddLitmusTest,
  useAdopt,
  useAnswerGate1,
  useAnswerGate2,
  useCloseIdea,
  useSavePreResearch,
  useStartSelection,
  serverErrors,
} from "@/api/intake"
import { useMe, useProject, useProjects } from "@/api/queries"
import { linkClass } from "@/components/view/app-link"
import { TwoStepButton } from "@/components/view/two-step-button"
import { type Candidate, EDITORIAL_LANES, adopterOf, decisionNote, sentBack, sentItBack, signersOf, waitingFor } from "@/lib/intake"
import { type LaunchProposal, type PlanErrors, checkPlan, list, oneOfRole, roleLabel, suggestKey, today } from "@/lib/investigation"
import { DossierSignOffs, Quote } from "./DossierSignOffs"
import { LaunchFields } from "./LaunchFields"
import { Moment } from "./Moment"
import { More } from "./More"
import { NextStep, type NextStepHandle } from "./NextStep"
import { ActForm, type Choice, Choices, PROBLEM_TEXT, PersonField, TextArea, TextField } from "./fields"
import { useNames } from "./people"

interface ActProps {
  candidate: Candidate
  onDone: () => void
}

const taskOf = (c: Candidate) => c.task?.id ?? ""
const ideaOf = (c: Candidate) => c.idea?.id ?? ""

/**
 * What a shared idea waits for, who acts, and the act itself (WL-REQ-1609).
 * Only the person who adopted the idea takes the acts of Selection; everyone
 * else reads who that is.
 */
export function IntakeNext({ candidate, onDone, ref }: ActProps & { ref?: Ref<NextStepHandle> }) {
  const me = useMe()
  const name = useNames()
  const adopter = adopterOf(candidate)
  const mine = adopter !== "" && adopter === me.id
  const props = { candidate, onDone }

  /** One step of Selection: the act for the adopter, and for others who does it */
  const selection = (yours: string, theirs: string, explain: string, form: ReactNode) => (
    <NextStep ref={ref} mine={mine} title={mine ? yours : `${name(adopter)} ${theirs}`}>
      <SentBack candidate={candidate} />
      <p>{explain}</p>
      {mine ? form : <p className="text-text-primary/75">Only {name(adopter)}, who adopted this idea, can do this.</p>}
      <WhoCanSign candidate={candidate} />
      <HandOver {...props} />
      {(mine && sentBack(candidate)) || sentItBack(candidate, me) ? <EndIdea {...props} /> : null}
    </NextStep>
  )

  switch (candidate.step) {
    case "adopt":
      return <Adopt ref={ref} {...props} />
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
        <Gate1Form {...props} />,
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
        <Gate2Form {...props} />,
      )
    case "sign_off":
      return <SignOffStep ref={ref} {...props} />
    default:
      return <Finished ref={ref} candidate={candidate} />
  }
}

function Adopt({ candidate, onDone, ref }: ActProps & { ref?: Ref<NextStepHandle> }) {
  const me = useMe()
  const adopt = useAdopt()
  const approver = ["editors", "science-leads"].find((g) => me.groups?.includes(g))
  return (
    <NextStep ref={ref} title="Someone has to adopt this idea">
      <p>Whoever adopts it takes it through Selection: the litmus test, pre-research and the decision to make it a project. Without someone, nothing happens to it.</p>
      {approver ? (
        <p>You can sign this idea off as {oneOfRole(approver)} later, but not if you adopt it: two other people have to approve it.</p>
      ) : null}
      <WhoCanSign candidate={candidate} />
      <div>
        <TwoStepButton confirm="Adopt this idea and take it through Selection" onConfirm={() => adopt.mutateAsync({ task: taskOf(candidate), assignee: me.id ?? "" }).then(onDone)}>
          Adopt this idea
        </TwoStepButton>
      </div>
      <HandOver candidate={candidate} onDone={onDone} />
    </NextStep>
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
        error={adopt.error}
        onSubmit={() => {
          setMissing(!person)
          if (person) adopt.mutate({ task: taskOf(candidate), assignee: person }, { onSuccess: onDone })
        }}
      >
        <PersonField
          label="Person"
          hint={
            candidate.phase === "editorial"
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
      <TwoStepButton confirm="Start Selection" onConfirm={() => start.mutateAsync(undefined).then(onDone)}>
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
      error={add.error}
      onSubmit={() => {
        setChecked(true)
        if (summary.trim() && date) add.mutate({ date, summary: summary.trim(), recommendations: lines(recommendations) }, { onSuccess: onDone })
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
      error={answer.error}
      onSubmit={() => {
        setChecked(true)
        if (value) answer.mutate({ value, notes: notes.trim() }, { onSuccess: onDone })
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

function PreResearchForm({ candidate, onDone }: ActProps) {
  const save = useSavePreResearch(ideaOf(candidate))
  const [findings, setFindings] = useState("")
  const [checked, setChecked] = useState(false)
  const found = lines(findings)
  return (
    <ActForm
      label="Pre-research"
      submit="Add the findings"
      pending={save.isPending}
      error={save.error}
      onSubmit={() => {
        setChecked(true)
        if (found.length) save.mutate({ date: today(), findings: found }, { onSuccess: onDone })
      }}
    >
      <TextArea
        label="What did you find?"
        hint={(candidate.round ?? 1) > 1 ? "One finding on each line. This replaces the list from the last round." : "One finding on each line. Add links to data and reports under Sources below."}
        rows={5}
        value={findings}
        onChange={setFindings}
        error={checked && !found.length ? "Write down at least one finding, even if it is that there is nothing to find." : undefined}
      />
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
      error={answer.error}
      onSubmit={() => {
        setChecked(true)
        if (!picked || notesMissing || (goes && Object.keys(checkPlan(plan, taken)).length)) return
        answer.mutate({ picked, notes: notes.trim(), ...(goes ? { proposal: plan } : {}) }, { onSuccess: onDone })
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

function SignOffStep({ candidate, onDone, ref }: ActProps & { ref?: Ref<NextStepHandle> }) {
  const me = useMe()
  const name = useNames()
  const plan = candidate.idea?.proposal
  return (
    <NextStep ref={ref} mine={waitingFor(candidate, me, name).mine} title="An Editor and the Science Lead each decide">
      <p>
        Both read this dossier as it stands now. When both approve the same version, the project {plan?.name ? `“${plan.name}”` : ""} starts at once, with its Crew, its dates and
        everything it has to deliver. If one sends it back, it goes through Selection again.
      </p>
      <DossierSignOffs candidate={candidate} onDecided={onDone} />
      <HandOver candidate={candidate} onDone={onDone} />
    </NextStep>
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

/** After Editorial Evaluation said no, the adopter or the role that said it can end the idea instead of trying again */
function EndIdea({ candidate, onDone }: ActProps) {
  const close = useCloseIdea(taskOf(candidate))
  const [reason, setReason] = useState("")
  const [checked, setChecked] = useState(false)
  return (
    <More title="End this idea instead">
      <ActForm
        label="End this idea"
        submit="End this idea for good"
        pending={close.isPending}
        error={close.error}
        onSubmit={() => {
          setChecked(true)
          if (reason.trim()) close.mutate(reason.trim(), { onSuccess: onDone })
        }}
      >
        <TextArea
          label="Why does it end here?"
          hint="The idea and everything found so far stay readable. Nothing more can be added."
          rows={2}
          value={reason}
          onChange={setReason}
          error={checked && !reason.trim() ? "Write why the idea ends here." : undefined}
        />
      </ActForm>
    </More>
  )
}

function Finished({ candidate, ref }: { candidate: Candidate; ref?: Ref<NextStepHandle> }) {
  const name = useNames()
  const { ended } = candidate
  const atGate2 = candidate.gates?.at(-1)?.answer?.picked?.[0] === "stop"
  if (candidate.phase === "promoted") {
    return (
      <NextStep ref={ref} title="This idea is now a project">
        <p>Both approvals came in and the project started. The dossier is kept as it was approved, and can no longer change.</p>
        <ProjectLink id={candidate.promoted_to ?? ""} />
      </NextStep>
    )
  }
  return (
    <NextStep ref={ref} title="Nothing: this idea was stopped">
      <p>
        {ended ? (
          <>
            {ended.by ? name(ended.by) : "Someone"} {atGate2 ? "stopped it at Gate 2" : "ended it after Editorial Evaluation sent it back"}, <Moment value={ended.at} />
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
    </NextStep>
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
