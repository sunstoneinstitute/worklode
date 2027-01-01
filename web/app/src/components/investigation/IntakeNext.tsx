import { Fragment, type ReactNode, type Ref } from "react"
import { Link } from "@tanstack/react-router"
import { useCrew, useMe, useProject } from "@/api/queries"
import { linkClass } from "@/components/view/app-link"
import { type Candidate, EDITORIAL_LANES, type IntakeRefusal, adopterOf, canSignOff, decisionNote, holdsRole, sentBack, sentBackTitle, signersOf } from "@/lib/intake"
import { list, oneOfRole, roleLabel } from "@/lib/investigation"
import { DossierSignOffs, Quote } from "./DossierSignOffs"
import { Moment } from "./Moment"
import { PROBLEM_TEXT } from "@/components/view/why"
import { NextStep, type NextStepHandle } from "./NextStep"
import { useNames } from "./people"

/**
 * What a shared idea waits for and who acts (WL-REQ-1609). Only the person
 * who adopted the idea takes the acts of Selection.
 */
export function IntakeNext({ candidate, ref }: { candidate: Candidate; ref?: Ref<NextStepHandle> }) {
  const { title, mine, body } = useStep(candidate)
  // One heading for every step: it holds the focus after an act, while the step below it changes
  return (
    <NextStep ref={ref} mine={mine} title={title}>
      <Fragment key={candidate.step}>{body}</Fragment>
    </NextStep>
  )
}

function useStep(candidate: Candidate): { title: string; mine?: boolean; body: ReactNode } {
  const me = useMe()
  const name = useNames()
  const adopter = adopterOf(candidate)

  /** One step of Selection, and who does it */
  const selection = (theirs: string, explain: string) => ({
    mine: adopter !== "" && adopter === me.id,
    title: `${name(adopter)} ${theirs}`,
    body: (
      <>
        <SentBack candidate={candidate} />
        <p>{explain}</p>
        <p className="text-text-primary/75">Only {name(adopter)}, who adopted this idea, can do this.</p>
        <WhoCanSign candidate={candidate} />
      </>
    ),
  })

  switch (candidate.step) {
    case "adopt":
      return { title: "Someone has to adopt this idea", body: <Adopt candidate={candidate} /> }
    case "start_selection":
      return selection(
        "starts Selection",
        "Selection finds out whether the idea is worth a project: a litmus test, a first yes or no, a few days of pre-research, and then the decision to go on.",
      )
    case "litmus":
      return selection(
        "adds the litmus test result",
        "The litmus test asks whether the idea fits Sunstone: does it matter to people, is there something new to find out, and are we the ones to do it?",
      )
    case "gate1":
      return selection(
        "answers Gate 1: is this idea worth a few days of pre-research?",
        "The litmus test result is below. The answer decides whether anyone spends time on it.",
      )
    case "pre_research":
      return selection(
        "adds what pre-research found",
        "Gate 1 said yes. Take a few days to see whether there is something here: what data exists, who has done this before, what looks surprising.",
      )
    case "gate2":
      return selection(
        "answers Gate 2: is this worth a full project?",
        "Pre-research is below. This is the last decision before an Editor and the Science Lead look at it.",
      )
    case "sign_off":
      return { mine: canSignOff(candidate, me), title: "An Editor and the Science Lead each decide", body: <SignOffStep candidate={candidate} /> }
    case "refused": {
      const refusal = candidate.refusal ?? {}
      return { mine: holdsRole(me, refusal.role ?? ""), title: sentBackTitle(refusal), body: <SentBackStep candidate={candidate} refusal={refusal} /> }
    }
    default:
      return {
        title: candidate.phase === "promoted" ? "This idea is now a project" : "Nothing: this idea was stopped",
        body: <Finished candidate={candidate} />,
      }
  }
}

function Adopt({ candidate }: { candidate: Candidate }) {
  const me = useMe()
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

function SignOffStep({ candidate }: { candidate: Candidate }) {
  const plan = candidate.idea?.proposal
  return (
    <>
      <p>
        Both read this dossier as it stands now. When both approve the same version, the project {plan?.name ? `“${plan.name}”` : ""} starts at once, with its Crew, its dates and
        everything it has to deliver. If one sends it back, that role says what happens next: another round of Selection, a pause, or the end.
      </p>
      <DossierSignOffs candidate={candidate} />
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
function SentBackStep({ candidate, refusal }: { candidate: Candidate; refusal: IntakeRefusal }) {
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
      <p>
        It can go through Selection again, wait, or end here. That is up to {oneOfRole(role)}. Nobody can answer a gate or sign the idea off before that.
      </p>
      {adopterOf(candidate) === me.id ? (
        <p>You adopted it, so you take it through Selection again if {oneOfRole(role)} asks for that. Until then you can still change the project plan.</p>
      ) : null}
      <WhoCanSign candidate={candidate} />
    </>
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
