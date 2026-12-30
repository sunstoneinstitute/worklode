import { useId } from "react"
import { useParams } from "@tanstack/react-router"
import { type Decision, useProjectDecisions } from "@/api/decisions"
import { asSentence } from "@/components/approval/words"
import { DecisionRow } from "@/components/decision/DecisionRow"
import { AppLink, RefLink } from "@/components/view/app-link"
import { KeepFocus } from "@/components/view/keep-focus"
import { Disclosure, Empty, Fact, Page, QueryPart, Section } from "@/components/view/page"
import { RowList } from "@/components/view/row-list"

/** A project's Decisions: the questions its tasks pose, the open ones first, and what was answered */
export function ProjectDecisions() {
  const { projectId } = useParams({ from: "/projects/$projectId/decisions" })
  const decisions = useProjectDecisions(projectId)
  return (
    <Page title="Decisions">
      <QueryPart query={decisions} noun="the decisions">
        {(rows) => (rows.length === 0 ? <Empty>No task in this project asks for a decision.</Empty> : <Lists rows={rows} />)}
      </QueryPart>
    </Page>
  )
}

function Lists({ rows }: { rows: Decision[] }) {
  const open = rows.filter((row) => row.status === "open")
  const answered = rows.filter((row) => row.status === "answered")
  const lapsed = rows.filter((row) => row.status === "lapsed")
  return (
    <KeepFocus present={open.map((row) => row.id)}>
      {(leaving) => (
        <>
          <Section title="Open" count={open.length || undefined}>
            {open.length === 0 ? <Empty>Every question is answered.</Empty> : null}
            {byTask(open).map((questions) => (
              <TaskQuestions key={questions[0].task} questions={questions} onAnswered={leaving} />
            ))}
          </Section>
          {answered.length ? (
            <Section title="Answered" count={answered.length}>
              <RowList label="Answered">
                {answered.map((row) => (
                  <DecisionRow key={row.id} decision={row} />
                ))}
              </RowList>
            </Section>
          ) : null}
          {lapsed.length ? (
            <Disclosure title="Never answered" count={lapsed.length}>
              <p className="text-text-primary/75">The task that asked was closed first.</p>
              <RowList label="Never answered">
                {lapsed.map((row) => (
                  <DecisionRow key={row.id} decision={row} />
                ))}
              </RowList>
            </Disclosure>
          ) : null}
        </>
      )}
    </KeepFocus>
  )
}

/** One task's open questions, under who decides them and what waits for them */
function TaskQuestions({ questions, onAnswered }: { questions: Decision[]; onAnswered: (id?: number) => void }) {
  const refusal = useId()
  const [{ task = "", task_title, decider, decider_name, holds_up = [], decide }] = questions
  return (
    <div className="flex min-w-0 flex-col gap-2 pb-3">
      <h3 className="wrap-anywhere">
        <RefLink refId={task} href={`/tasks/${task}`} /> {task_title}
      </h3>
      <p className="flex flex-wrap gap-x-4 gap-y-1 text-13 wrap-anywhere text-text-primary/75">
        <Fact label="Who decides">{decider_name || decider || "whoever in the crew answers first"}</Fact>
        {holds_up.length ? (
          <span>
            <span className="text-text-primary/60">Holds up</span>{" "}
            {holds_up.map((waiting, i) => (
              <span key={waiting}>
                {i ? ", " : null}
                <AppLink href={`/tasks/${waiting}`}>{waiting}</AppLink>
              </span>
            ))}
          </span>
        ) : null}
        {decide?.reason ? <span id={refusal}>{asSentence(decide.reason)}</span> : null}
      </p>
      <RowList label={`Questions of ${task}`}>
        {questions.map((row) => (
          <DecisionRow key={row.id} decision={row} inTask refusal={refusal} onAnswered={() => onAnswered(row.id)} />
        ))}
      </RowList>
    </div>
  )
}

/** The rows under the task that asks them, both in the order they came */
function byTask(rows: Decision[]) {
  const tasks = new Map<string, Decision[]>()
  for (const row of rows) tasks.set(row.task ?? "", [...(tasks.get(row.task ?? "") ?? []), row])
  return [...tasks.values()]
}
