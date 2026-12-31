import { useState } from "react"
import { toast } from "sonner"
import { type Decision, useAnswerDecision } from "@/api/decisions"
import { Button } from "@/components/ui/button"
import { AppLink, RefLink } from "@/components/view/app-link"
import { Fact } from "@/components/view/page"
import { Row } from "@/components/view/row-list"
import { ShortBody } from "@/components/view/short-body"
import { Time } from "@/components/view/time"
import type { Blocks } from "@/editor/BodyEditor"
import { BodyView } from "@/editor/BodyView"
import { AnswerForm } from "./AnswerForm"
import { YES_NO, picksHint } from "./words"

/**
 * One question: what is asked, the options, and the answer or the act of
 * giving it. The server says whether the viewer may answer. `refusal` is the
 * id of the element that says why not. `inTask` leaves out the task, for a
 * list that already names it.
 */
export function DecisionRow({ decision, inTask, refusal, onAnswered }: { decision: Decision; inTask?: boolean; refusal?: string; onAnswered?: () => void }) {
  const answer = useAnswerDecision()
  const [answering, setAnswering] = useState(false)
  // Cancelling the form puts focus back on the button that opened it
  const [cancelled, setCancelled] = useState(false)
  const open = decision.status === "open"
  const options = decision.options ?? []
  const several = decision.response_type === "multi_select"

  const act =
    open && !answering ? (
      <Button
        type="button"
        variant="outline"
        autoFocus={cancelled}
        disabled={!decision.decide?.allowed}
        title={decision.decide?.reason}
        aria-describedby={decision.decide?.allowed ? undefined : refusal}
        onClick={() => setAnswering(true)}
      >
        Answer
      </Button>
    ) : undefined

  return (
    <Row side={act}>
      <div className="font-medium wrap-anywhere">
        {decision.question_blocks?.length ? <ShortBody blocks={decision.question_blocks} /> : decision.question}
      </div>
      <p className="flex flex-wrap gap-x-4 gap-y-1 text-13 wrap-anywhere text-text-primary/75">
        <Fact label="Key">
          <span className="font-mono">{inTask ? decision.key : `${decision.task}/${decision.key}`}</span>
        </Fact>
        <Fact label="Group">{decision.group}</Fact>
        {inTask ? null : <AppLink href={`/tasks/${decision.task}`}>{decision.task_title || decision.task}</AppLink>}
        {decision.answer ? (
          <Fact label="Decided by">
            {decision.decided_by_name || decision.decided_by} <Time value={decision.decided_at} age />
          </Fact>
        ) : null}
      </p>
      {decision.answer ? <Answer decision={decision} /> : null}
      {decision.accepts ? (
        <p>
          An answer here does not accept the plan. Accept it on the page of <RefLink refId={decision.accepts.text ?? ""} href={decision.accepts.url} />.
        </p>
      ) : null}
      {!decision.answer && !answering && options.length > 0 ? (
        <div className="flex flex-col gap-1">
          {several ? <p>{picksHint(decision)}</p> : null}
          <ul className="ml-5 list-disc wrap-anywhere">
            {options.map((option) => (
              <li key={option.label}>
                {option.label}
                {option.description ? <span className="text-text-primary/75">: {option.description}</span> : null}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
      {decision.context_blocks?.length ? <Context decision={decision} /> : null}
      {answering ? (
        <AnswerForm
          decision={decision}
          onSubmit={async (given) => {
            await answer.mutateAsync({ decision, answer: given })
            toast.success(`Answered ${decision.task}/${decision.key}`)
            onAnswered?.()
          }}
          onCancel={() => {
            setCancelled(true)
            setAnswering(false)
          }}
        />
      ) : null}
    </Row>
  )
}

/** What was chosen or written, its reason, and what was not chosen */
function Answer({ decision }: { decision: Decision }) {
  const { picked = [], value = "", freetext, notes } = decision.answer ?? {}
  const others = (decision.options ?? []).filter((option) => !picked.includes(option.label ?? ""))
  return (
    <div className="flex flex-col gap-1 wrap-anywhere">
      <p className="whitespace-pre-line">
        <Fact label="Answer">
          <strong className="font-medium">{picked.length ? picked.join(", ") : freetext || (YES_NO[value] ?? value)}</strong>
        </Fact>
      </p>
      {notes ? (
        <p className="whitespace-pre-line">
          <Fact label="Reason">{notes}</Fact>
        </p>
      ) : null}
      {others.length ? (
        <p>
          <Fact label="Not chosen">{others.map((option) => option.label).join(", ")}</Fact>
        </p>
      ) : null}
    </div>
  )
}

/** The question's background, which stays closed until someone wants it. Its body is drawn on the first opening. */
function Context({ decision }: { decision: Decision }) {
  const [opened, setOpened] = useState(false)
  return (
    <details onToggle={(event) => event.currentTarget.open && setOpened(true)}>
      <summary className="w-fit cursor-pointer text-text-primary/75 hover:text-text-primary">Background</summary>
      <div className="pt-2">{opened ? <BodyView blocks={decision.context_blocks as Blocks} /> : null}</div>
    </details>
  )
}
