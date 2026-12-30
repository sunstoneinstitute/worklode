import type { ReactNode } from "react"
import { Link } from "@tanstack/react-router"
import { useAdopt, useIntake } from "@/api/intake"
import { useMe } from "@/api/queries"
import { Moment } from "@/components/investigation/Moment"
import { useNames } from "@/components/investigation/people"
import { Button } from "@/components/ui/button"
import { linkClass } from "@/components/view/app-link"
import { Chip } from "@/components/view/chip"
import { Disclosure, Empty, Fact, Page, QueryPart, Section } from "@/components/view/page"
import { TwoStepButton } from "@/components/view/two-step-button"
import { type Candidate, waitingFor } from "@/lib/intake"
import { formatDay } from "@/lib/investigation"

/**
 * Every shared idea, grouped by where it stands (WL-REQ-342): what it waits
 * for and on whom, and Adopt for the ones nobody has taken on.
 */
export function Intake() {
  const intake = useIntake()
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <Page
        title="Intake"
        actions={
          <Button asChild className="px-4">
            <Link to="/ideas/new">New idea</Link>
          </Button>
        }
        meta={<span className="max-w-3xl">Every idea that has been shared. Someone adopts it, Selection finds out whether it is worth a project, and an Editor and the Science Lead decide.</span>}
      >
        <QueryPart query={intake} noun="the shared ideas">
          {(candidates) => <Groups candidates={candidates} />}
        </QueryPart>
      </Page>
    </div>
  )
}

function Groups({ candidates }: { candidates: Candidate[] }) {
  const me = useMe()
  const name = useNames()
  // The reader's own turn first, then whoever has waited longest
  const inPhase = (keep: (c: Candidate) => boolean) =>
    candidates.filter(keep).sort((a, b) => Number(waitingFor(b, me, name).mine) - Number(waitingFor(a, me, name).mine) || lastChange(a).localeCompare(lastChange(b)))
  const adoptable = inPhase((c) => c.step === "adopt")
  const selection = inPhase((c) => (c.phase === "idea" && c.step !== "adopt") || c.phase === "selection")
  const editorial = inPhase((c) => c.phase === "editorial")
  const newestFirst = (keep: (c: Candidate) => boolean) => candidates.filter(keep).sort((a, b) => lastChange(b).localeCompare(lastChange(a)))
  const promoted = newestFirst((c) => c.phase === "promoted")
  const killed = newestFirst((c) => c.phase === "killed")

  if (candidates.length === 0) {
    return (
      <Empty>
        No idea has been shared yet.{" "}
        <Link to="/ideas/new" className={linkClass}>
          Write one down
        </Link>
        , or share one from{" "}
        <Link to="/ideas" className={linkClass}>
          your ideas
        </Link>
        . It then shows up here for someone to adopt.
      </Empty>
    )
  }
  return (
    <>
      <Group title="Waiting for someone to adopt" ideas={adoptable} empty="Every shared idea has someone who takes it further." />
      <Group title="In Selection" ideas={selection} empty="No idea is in Selection. Adopt one to start." />
      <Group title="In Editorial Evaluation" ideas={editorial} empty="No idea is waiting for an Editor and the Science Lead." />
      <div>
        <Done title="Became projects" ideas={promoted} empty="None yet." />
        <Done title="Stopped" ideas={killed} empty="None yet." />
      </div>
    </>
  )
}

function lastChange(c: Candidate) {
  return c.facts?.at(-1)?.at ?? c.idea?.shared ?? ""
}

function Group({ title, ideas, empty }: { title: string; ideas: Candidate[]; empty: string }) {
  return (
    <Section title={title} count={ideas.length}>
      {ideas.length ? <Rows ideas={ideas} /> : <Empty>{empty}</Empty>}
    </Section>
  )
}

function Done({ title, ideas, empty }: { title: string; ideas: Candidate[]; empty: string }) {
  return (
    <Disclosure title={title} count={ideas.length}>
      {ideas.length ? <Rows ideas={ideas} /> : <Empty>{empty}</Empty>}
    </Disclosure>
  )
}

function Rows({ ideas }: { ideas: Candidate[] }) {
  return (
    <ul className="flex flex-col gap-2.5">
      {ideas.map((c) => (
        <IdeaRow key={c.task?.id} candidate={c} />
      ))}
    </ul>
  )
}

function IdeaRow({ candidate: c }: { candidate: Candidate }) {
  const me = useMe()
  const name = useNames()
  const adopt = useAdopt()
  const waiting = waitingFor(c, me, name)
  let act: ReactNode = null
  if (c.step === "adopt") {
    act = (
      <TwoStepButton confirm="Adopt it and take it through Selection" onConfirm={() => adopt.mutateAsync({ task: c.task?.id ?? "", assignee: me.id ?? "" })}>
        Adopt
      </TwoStepButton>
    )
  } else if (c.phase === "promoted" && c.promoted_to) {
    act = (
      <Link to="/projects/$projectId" params={{ projectId: c.promoted_to }} className={linkClass}>
        Open the project
      </Link>
    )
  }
  return (
    <li className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 rounded-card bg-surface p-5">
      <div className="flex min-w-0 flex-1 basis-80 flex-col gap-1.5">
        <div className="flex flex-wrap items-center gap-2">
          <Link to="/ideas/$ideaId/intake" params={{ ideaId: c.idea?.id ?? "" }} className={`text-base font-medium wrap-anywhere ${linkClass}`}>
            {c.idea?.title || "Untitled idea"}
          </Link>
          {waiting.mine ? <Chip tone="warn">Your turn</Chip> : null}
        </div>
        {c.step === "adopt" ? null : <p>{waiting.text}</p>}
        <p className="flex flex-wrap gap-x-4 gap-y-1 text-13 text-text-primary/75">
          <Fact label="Written by">{name(c.idea?.author ?? "")}</Fact>
          <Fact label="Shared">{c.idea?.shared ? formatDay(c.idea.shared) : ""}</Fact>
          <Fact label="Last change">{c.facts?.length ? <Moment value={c.facts.at(-1)?.at} /> : ""}</Fact>
        </p>
      </div>
      {act}
    </li>
  )
}
