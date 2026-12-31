import { type ReactNode, useState } from "react"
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
import { type IntakeRow, waitingFor } from "@/lib/intake"
import { formatDay, oneOfRole } from "@/lib/investigation"
import { asSentence } from "@/lib/sentence"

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
          {(ideas) => <Groups ideas={ideas} />}
        </QueryPart>
        <Ended />
      </Page>
    </div>
  )
}

function Groups({ ideas }: { ideas: IntakeRow[] }) {
  // The reader's own turn first, then whoever has waited longest
  const inPhase = (keep: (c: IntakeRow) => boolean) =>
    ideas.filter(keep).sort((a, b) => Number(b.your_turn) - Number(a.your_turn) || (a.changed_at ?? "").localeCompare(b.changed_at ?? ""))
  const adoptable = inPhase((c) => c.step === "adopt")
  const selection = inPhase((c) => (c.phase === "idea" && c.step !== "adopt") || c.phase === "selection")
  // Its own group, the parked ones last: these wait for one role to say what happens next
  const back = inPhase((c) => c.step === "refused").sort((a, b) => Number(!!a.refusal?.parked) - Number(!!b.refusal?.parked))
  const editorial = inPhase((c) => c.phase === "editorial" && c.step !== "refused")

  if (ideas.length === 0) {
    return (
      <Empty>
        No shared idea is open right now.{" "}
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
      {back.length ? <Group title="Sent back by an Editor or the Science Lead" ideas={back} empty="" /> : null}
    </>
  )
}

/** The ideas that wait for nothing any more, read when somebody asks for them */
function Ended() {
  const [asked, setAsked] = useState(false)
  const ended = useIntake({ ended: true, enabled: asked })
  const part = (title: string, phase: string) => {
    const ideas = ended.data?.filter((c) => c.phase === phase).sort((a, b) => (b.changed_at ?? "").localeCompare(a.changed_at ?? ""))
    return (
      <Disclosure title={title} count={ideas?.length} onToggle={(open) => open && setAsked(true)}>
        <QueryPart query={ended} noun="these ideas">
          {() => (ideas?.length ? <Rows ideas={ideas} /> : <Empty>None yet.</Empty>)}
        </QueryPart>
      </Disclosure>
    )
  }
  return (
    <div>
      {part("Became projects", "promoted")}
      {part("Stopped", "killed")}
    </div>
  )
}

function Group({ title, ideas, empty }: { title: string; ideas: IntakeRow[]; empty: string }) {
  return (
    <Section title={title} count={ideas.length}>
      {ideas.length ? <Rows ideas={ideas} /> : <Empty>{empty}</Empty>}
    </Section>
  )
}

function Rows({ ideas }: { ideas: IntakeRow[] }) {
  return (
    <ul className="flex flex-col gap-2.5">
      {ideas.map((c) => (
        <IdeaRow key={c.task?.id} idea={c} />
      ))}
    </ul>
  )
}

function IdeaRow({ idea: c }: { idea: IntakeRow }) {
  const me = useMe()
  const name = useNames()
  const adopt = useAdopt()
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
          {c.your_turn ? <Chip tone="warn">Your turn</Chip> : null}
        </div>
        {c.step === "adopt" ? null : <p className="wrap-anywhere">{waitingFor(c, name)}</p>}
        {c.refusal ? <p>{c.your_turn ? "You say" : `${asSentence(oneOfRole(c.refusal.role ?? ""), "")} says`} what happens next.</p> : null}
        <p className="flex flex-wrap gap-x-4 gap-y-1 text-13 text-text-primary/75">
          <Fact label="Written by">{name(c.idea?.author ?? "")}</Fact>
          <Fact label="Shared">{c.idea?.shared ? formatDay(c.idea.shared) : ""}</Fact>
          <Fact label="Last change"><Moment value={c.changed_at} /></Fact>
        </p>
      </div>
      {act}
    </li>
  )
}
