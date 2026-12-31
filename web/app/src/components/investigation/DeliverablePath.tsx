import { type ReactNode, useId, useRef, useState } from "react"
import { perform } from "@/api/intake"
import { useDecideVersion, useDeliverableVersions, useExplainImpact, useReportPublished, useVersionGate } from "@/api/stage"
import { useMe } from "@/api/queries"
import { Overtaken } from "@/components/approval/Overtaken"
import { Button } from "@/components/ui/button"
import { LoadError } from "@/components/ui/load-state"
import { linkClass } from "@/components/view/app-link"
import { Chip, type Tone } from "@/components/view/chip"
import { KeepRefusals } from "@/components/view/kept-refusal"
import { TwoStepButton } from "@/components/view/two-step-button"
import { useSeenVersion } from "@/hooks/use-seen-version"
import { type FreeFocus } from "@/lib/focus"
import { type Approval, decisionNote } from "@/lib/intake"
import { list, oneOfRole, roleLabel, stageLabel } from "@/lib/investigation"
import { asSentence } from "@/lib/sentence"
import {
  type DeliverableVersion,
  type ImpactQuestion as Question,
  type Live,
  type PublishGate,
  type UpstreamChange,
  approversOf,
  isOpen,
  mayDecide,
  openedAgain,
  otherReasons,
  standing,
  upstreamOf,
  versionBlock,
  versionLabel,
} from "@/lib/signoffs"
import { DecisionForm } from "./DecisionForm"
import { Quote } from "./DossierSignOffs"
import { LazyDetails } from "./LazyDetails"
import { Moment } from "./Moment"
import { More } from "./More"
import { SubmitVersion } from "./SubmitVersion"
import { WebLink } from "./WebLink"
import { WithdrawnSignOffs } from "./WithdrawnSignOffs"
import { ActForm, TextArea } from "./fields"
import { useNames, useWho } from "./people"

/**
 * One deliverable on the project's path: its current version, who signed it
 * off or has to, whether it is live, and every act on it. A sign-off covers
 * the version on screen and no other.
 */
export function DeliverablePath({
  gate,
  gates,
  live,
  opens,
  onCrew,
  closed,
}: {
  gate: PublishGate
  /** Every deliverable of the project, to name what this one is built on */
  gates: PublishGate[]
  live: Live | undefined
  /** The stage that has to start before it takes versions; "" when it takes them now */
  opens: string
  onCrew: boolean
  closed: boolean
}) {
  const id = gate.deliverable ?? ""
  const name = gate.name ?? ""
  const heading = useRef<HTMLHeadingElement>(null)
  const versions = useDeliverableVersions(id, gate.version ?? "")
  const current = versions.data?.find((v) => v.revision === gate.version)
  const version = asSentence(versionLabel(gate.version), "")
  const me = useMe()
  // Only someone about to decide has to be told that the version moved under them
  const decides = !!current && mayDecide(gate, current.created_by ?? "", me) !== ""
  const seen = useSeenVersion(gate.version ?? "", () => !!current && !decides)
  // Nobody decides on a version whose link and note are not on screen
  const paused = !gate.version
    ? ""
    : !current
      ? versions.isError
        ? `You can decide once ${versionLabel(gate.version)} has been read.`
        : `${version} is loading. You can decide once it is on screen.`
      : seen.changed
        ? "Read the new version first, then decide."
        : ""
  const { tone, label } = standing(gate, live, opens)
  // Why nobody submits a version here now, "" when the reader can
  const noNew = closed
    ? "This project is closed, so no new version can come in."
    : opens
      ? `New versions can come in once the project is back in ${stageLabel(opens)}.`
      : gate.submit_blocked
        ? asSentence(gate.submit_blocked)
        : onCrew
          ? ""
          : "Only the Crew submits versions, and you are not on it any more."
  // After an act the card itself is read out, with its new state
  const settle = (free: FreeFocus = () => true) => requestAnimationFrame(() => free() && heading.current?.focus())

  return (
    <li id={`deliverable-${id}`} className="flex min-w-0 scroll-mt-24 flex-col gap-4 rounded-card bg-surface p-5">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
        <h3 ref={heading} tabIndex={-1} className="text-base font-medium outline-none">
          {name}
        </h3>
        <Chip tone={tone}>{label}</Chip>
        {gate.published && gate.impact?.length ? <Chip tone="bad">Approval in doubt</Chip> : null}
      </div>

      <KeepRefusals onKept={() => settle()}>
        {gate.version ? <CurrentVersion gate={gate} version={current} /> : <NothingYet gate={gate} opens={opens} />}

        {gate.version && !current && versions.isError ? (
          <LoadError message={`Couldn't load who submitted ${versionLabel(gate.version)}, and its link.`} onRetry={() => void versions.refetch()} />
        ) : null}

        {/* Whose version it is decides whether it is news to the reader, so this waits for it */}
        {seen.changed && current ? (
          <div role="alert" className="flex flex-col items-start gap-2.5 rounded-card border border-divider-line/40 bg-secondary p-4">
            <p className="font-medium">{version} came in while you had this open. Read it before you sign it off.</p>
            <Button
              type="button"
              variant="outline"
              className="px-4"
              onClick={() => {
                seen.markSeen()
                settle()
              }}
            >
              I have read {versionLabel(gate.version)}
            </Button>
          </div>
        ) : null}

        {gate.version
          ? gate.impact?.map((a) => <ImpactQuestion key={a.id} question={a} gate={gate} gates={gates} built={current} closed={closed} paused={paused} onDone={settle} />)
          : null}

        {gate.version && !closed ? <OpenedAgain gate={gate} /> : null}

        {gate.version ? (
          <SignOffs gate={gate} submitter={current?.created_by ?? ""} closed={closed} paused={paused} onDone={settle} />
        ) : null}

        <PublishState gate={gate} live={live} closed={closed} onDone={settle} />

        {closed ? null : opens ? gate.version ? <p className="text-text-primary/75">{noNew}</p> : null : gate.submit_blocked ? <p>{noNew}</p> : null}

        <More title={gate.version ? "Submit a new version" : "Submit the first version"} gone={noNew}>
          {gate.version && gate.sign_offs?.length ? <p className="pb-3">A new version needs every sign-off again. The ones given so far stay in the history.</p> : null}
          <SubmitVersion deliverable={id} name={name} needsCommit={!!gate.needs_commit} onDone={settle} />
        </More>

        <WithdrawnSignOffs gate={gate} />
        {(versions.data?.length ?? 0) > 1 ? <Earlier deliverable={id} versions={versions.data!.filter((v) => v.revision !== gate.version)} /> : null}
      </KeepRefusals>
    </li>
  )
}

function NothingYet({ gate, opens }: { gate: PublishGate; opens: string }) {
  const name = useNames()
  const roles = [...new Set((gate.sign_offs ?? []).map((a) => (a.required_role ? oneOfRole(a.required_role) : a.required_actor ? name(a.required_actor) : "one more person")))]
  return (
    <p className="text-text-primary/75">
      {opens ? `The first version can come in once the project is in ${stageLabel(opens)}${gate.submit_blocked ? " and everything it is built on is finished" : ""}.` : roles.length ? null : "Someone on the Crew submits the first version."}{" "}
      {roles.length ? `${opens ? "It then" : "Once there is a version, it"} needs sign-off by ${list(roles)}.` : null}
    </p>
  )
}

/** A version by its number, who and when, with its exact id for whoever has to quote it */
function CurrentVersion({ gate, version }: { gate: PublishGate; version: DeliverableVersion | undefined }) {
  const name = useNames()
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <p>
        <span className="font-medium">{asSentence(versionLabel(gate.version), "")}</span>
        {version ? (
          <>
            {" "}
            by {name(version.created_by ?? "")}, <Moment value={version.created_at} />
            {version.url ? (
              <>
                {" · "}
                <WebLink href={version.url}>Open it</WebLink>
              </>
            ) : null}
          </>
        ) : null}
      </p>
      {version?.note ? <p className="whitespace-pre-line">{version.note}</p> : null}
      {version?.ref ? <ExactId id={version.ref} /> : null}
    </div>
  )
}

function ExactId({ id }: { id: string }) {
  return (
    <p className="text-13 text-text-primary/75">
      Exact version: <span className="font-mono text-xs break-all">{id}</span>
    </p>
  )
}

/** Who has signed this version off, and the act for whoever still has to */
function SignOffs({ gate, submitter, closed, paused, onDone }: { gate: PublishGate; submitter: string; closed: boolean; paused: string; onDone: (free: FreeFocus) => void }) {
  const rows = gate.sign_offs ?? []
  if (rows.length === 0) return otherReasons(gate).length ? null : <p>No sign-off is required for this one.</p>
  return (
    <ul aria-label={`Sign-offs of ${gate.name}`} className="flex min-w-0 flex-col gap-3">
      {rows.map((a) => (
        <SignOff key={a.id} approval={a} gate={gate} submitter={submitter} closed={closed} paused={paused} onDone={onDone} />
      ))}
    </ul>
  )
}

function SignOff({ approval: a, gate, submitter, closed, paused, onDone }: { approval: Approval; gate: PublishGate; submitter: string; closed: boolean; paused: string; onDone: (free: FreeFocus) => void }) {
  const me = useMe()
  const name = useNames()
  const who = useWho()
  const decide = useDecideVersion()
  const again = closed ? undefined : openedAgain(gate, a)
  const role = roleLabel(a.required_role ?? "") || "Reviewer"
  const note = decisionNote(a)
  const by = a.resolving_actor ? name(a.resolving_actor) : ""
  const block = versionBlock(a, submitter, me, name)
  const outcome: Record<string, ReactNode> = {
    approved: `${by} approved it`,
    changes_requested: `${by} asked for changes`,
    rejected: `${by} turned it down. It needs a new version`,
  }
  const chip: Record<string, [Tone, string]> = { approved: ["good", "Approved"], changes_requested: ["bad", "Changes asked for"], rejected: ["bad", "Turned down"] }
  const [tone, state] = chip[a.state ?? ""] ?? ["warn", again ? "Opened again" : "Waiting"]
  // Why the reader cannot decide it now, "" when they can
  const no = closed
    ? "This project is closed, so nothing can be signed off any more."
    : isOpen(a)
      ? block
      : a.state === "approved"
        ? `${by} gave this sign-off while you were writing.`
        : `${by} turned this version down while you were writing.`
  const row = useRef<HTMLParagraphElement>(null)
  // A sign-off stays open when somebody asks for changes, and opens again when an approval no longer holds:
  // whoever decides next has to have read that. One that was closed here a moment ago had no decision under way.
  const stands = a.resolving_actor || again?.change.answered_by
  const seen = useSeenVersion(a.decision_sha256 ?? "", (since) => no !== "" || !since || !stands || stands === me.id)
  const news = seen.changed && !paused && stands ? name(stands) : ""
  return (
    <li className="flex min-w-0 flex-col gap-2 border-l-2 border-divider-line/25 pl-4">
      <p ref={row} tabIndex={-1} className="flex flex-wrap items-center gap-x-2 gap-y-1 outline-none">
        <span className="font-medium">{role}</span>
        <Chip tone={tone}>{state}</Chip>
        <span>
          {outcome[a.state ?? ""] ? (
            <>
              {outcome[a.state ?? ""]}, <Moment value={a.resolved_at} />
            </>
          ) : closed ? (
            "Was not given"
          ) : (
            `${again?.approvedBy ? `${asSentence(who(again.approvedBy), "")} had approved it. ` : ""}${block || "Waiting for you."}`
          )}
        </span>
      </p>
      {note ? <Quote>{note}</Quote> : null}
      {news ? (
        <div role="alert" className="flex flex-col items-start gap-2.5 rounded-card bg-secondary p-4">
          <p className="font-medium">
            {again ? `${news} said while you had this open that the approval of this version no longer holds. Read why` : `${news} decided while you had this open. Read what they say`} before you decide.
          </p>
          <Button
            type="button"
            variant="outline"
            className="px-4"
            onClick={() => {
              seen.markSeen()
              row.current?.focus()
            }}
          >
            I have read it
          </Button>
        </div>
      ) : null}
      {/* Changes asked for keep the sign-off open: it can still be given on this version */}
      <More title="Decide again" plain={a.state !== "changes_requested"} gone={no}>
        <DecisionForm
          label={`${role} sign-off of ${gate.name}`}
          approve={`Approve ${versionLabel(gate.version)}`}
          refuse="Ask for changes"
          refuseHint="Needed when you ask for changes: say what has to be different."
          pending={decide.isPending}
          paused={news ? `Read what ${news} ${again ? "said" : "decided"} first, then decide.` : paused}
          onDecide={(verdict, text) => perform(decide, { approval: a, verdict: verdict === "approve" ? "approve" : "request_changes", note: text }, onDone)}
        />
      </More>
    </li>
  )
}

/** Why sign-offs that were given are asked for again: what changed, in which version, by whom, and who said that it matters */
function OpenedAgain({ gate }: { gate: PublishGate }) {
  const who = useWho()
  const changes = [...new Set((gate.sign_offs ?? []).map((a) => openedAgain(gate, a)?.change))].filter((c) => c !== undefined)
  return changes.map((c) => (
    <section key={c.approval} aria-label={`Why sign-offs of ${gate.name} opened again`} className="flex min-w-0 flex-col gap-1.5 rounded-card bg-secondary p-4">
      <h4 className="font-medium">Opened again because the {c.name?.toLowerCase()} changed</h4>
      <WhatChanged change={c} />
      <p className="pt-1.5">
        {asSentence(who(c.answered_by ?? ""), "")} looked at the change and said that the approvals no longer hold, <Moment value={c.answered_at} />.
      </p>
      {c.answer ? <Quote>{c.answer}</Quote> : null}
    </section>
  ))
}

/** The gate names a version that something is built on; its link comes with the version itself */
function useUpstreamVersion(deliverable = "", revision = "") {
  const versions = useDeliverableVersions(deliverable, revision)
  const version = versions.data?.find((v) => v.revision === revision)
  return { version, failed: versions.isError && !version, retry: () => void versions.refetch() }
}

/** The version of something this deliverable is built on that put approvals in question */
function WhatChanged({ change: c, before }: { change: UpstreamChange; before?: string }) {
  const who = useWho()
  const { version, failed, retry } = useUpstreamVersion(c.deliverable, c.revision)
  return (
    <>
      <p>
        {asSentence(who(c.submitted_by ?? ""), "")} submitted {versionLabel(c.revision)} of the {c.name?.toLowerCase()}, <Moment value={c.submitted_at} />
        {before ? `; this was built on ${versionLabel(before)}` : ""}.
        {version?.url ? (
          <>
            {" "}
            <WebLink href={version.url}>Open the change</WebLink>
          </>
        ) : null}
      </p>
      {c.note ? <Quote>{c.note}</Quote> : null}
      {failed ? <LoadError message={`Couldn't load ${versionLabel(c.revision)} of the ${c.name?.toLowerCase()}, so its link is missing here.`} onRetry={retry} /> : null}
    </>
  )
}

/**
 * Something this deliverable is built on changed after people approved it.
 * Whoever submitted it says what the change means here; then one of those who
 * approved it says whether that still holds, and a no opens the sign-offs again.
 * One that was open when the project closed stays to be read.
 */
function ImpactQuestion({
  question,
  gate,
  gates,
  built,
  closed,
  paused,
  onDone,
}: {
  question: Question
  gate: PublishGate
  gates: PublishGate[]
  built: DeliverableVersion | undefined
  closed: boolean
  /** Why nothing on this version can be decided now */
  paused: string
  onDone: (free: FreeFocus) => void
}) {
  const me = useMe()
  const name = useNames()
  const decide = useDecideVersion()
  const heading = useRef<HTMLHeadingElement>(null)
  const upstream = upstreamOf(question)
  const upstreamName = gates.find((g) => g.deliverable === upstream?.deliverable)?.name ?? "Something it is built on"
  const change = gate.changes?.find((c) => c.approval === question.id)
  const before = built?.built_on?.find((b) => b.deliverable === upstream?.deliverable)?.revision
  const { version: loaded, failed } = useUpstreamVersion(upstream?.deliverable, upstream?.revision)
  // One question stays open while what it is about moves on to newer versions
  const seen = useSeenVersion(question.subject_revision ?? "")
  // The answer judges the explanation. The first one, and one the reader wrote here, is no news to them.
  const [own, setOwn] = useState<string>()
  const explanation = useSeenVersion(question.note ?? "", (since) => !since || !question.note || question.note === own)
  const approvers = approversOf(gate)
  const mine = approvers.includes(me.id ?? "")
  const mayAnswer = !!question.decide?.allowed
  const mayExplain = !!question.write_note?.allowed
  // A newer version takes the explanation away, and with it the right to answer:
  // an answer being written stays, and waits for the next explanation
  const [answering, setAnswering] = useState(mayAnswer)
  if (mayAnswer && !answering) setAnswering(true)
  const title = mine
    ? `${upstreamName} changed after you approved this ${gate.name?.toLowerCase()}. Does your approval still hold?`
    : `${upstreamName} changed after ${list(approvers.map(name)) || "someone"} approved this. Does ${approvers.length > 1 ? "their" : "the"} approval still hold?`
  const newer = `${asSentence(versionLabel(upstream?.revision), "")} of the ${upstreamName.toLowerCase()}`
  let wait = ""
  if (!mayAnswer) wait = asSentence(question.decide?.reason ?? "")
  else if (failed) wait = `You can answer once ${versionLabel(upstream?.revision)} of the ${upstreamName.toLowerCase()} has been read.`
  else if (!loaded) wait = `${newer} is loading. You can answer once it is on screen.`
  else if (seen.changed || explanation.changed) wait = "Read what changed first, then answer."
  const waiting = list(approvers.map(name)) || "someone who approved it"
  let news = ""
  if (loaded && seen.changed && (mayAnswer || mayExplain)) news = `${newer} came in while you had this open. Read what changed before you ${mayAnswer ? "answer" : "explain it"}.`
  else if (!seen.changed && explanation.changed && mayAnswer) news = "Somebody changed what it means here while you had this open. Read it before you answer."
  return (
    <section aria-label={`Question about ${upstreamName}`} className="flex min-w-0 flex-col gap-3 rounded-card border border-divider-line/40 bg-secondary p-4">
      <h4 ref={heading} tabIndex={-1} className="font-medium outline-none">
        {title}
      </h4>
      {news ? (
        <div role="alert" className="flex flex-col items-start gap-2.5">
          <p className="font-medium">{news}</p>
          <Button
            type="button"
            variant="outline"
            className="px-4"
            onClick={() => {
              seen.markSeen()
              explanation.markSeen()
              heading.current?.focus()
            }}
          >
            I have read what changed
          </Button>
        </div>
      ) : null}
      <div className="flex flex-col gap-1.5">
        {change ? <WhatChanged change={change} before={before} /> : <p>{upstreamName} is now at {versionLabel(upstream?.revision)}.</p>}
        {question.note ? (
          <>
            <p className="font-medium">What it means here</p>
            <Quote>{question.note}</Quote>
          </>
        ) : null}
      </div>
      {closed ? null : mayExplain ? (
        <ExplainImpact question={question} revision={seen.seen} onSend={setOwn} onDone={onDone} />
      ) : question.note || mine ? null : (
        <p>{asSentence(question.write_note?.reason ?? "")}</p>
      )}
      {closed ? (
        <p>Nobody had answered this when the project closed.</p>
      ) : answering ? (
        <DecisionForm
          label={`Does the approval of ${gate.name} still hold?`}
          approve="Yes, it still holds"
          refuse="No, look at it again"
          refuseHint="Needed when it does not hold: say what has to be checked. Every sign-off on this version then opens again."
          pending={decide.isPending}
          paused={paused || wait}
          onDecide={(verdict, note) => perform(decide, { approval: question, verdict: verdict === "approve" ? "approve" : "request_changes", note }, onDone)}
        />
      ) : mine ? (
        <p>{asSentence(question.decide?.reason ?? "")}</p>
      ) : question.note ? (
        <p>Waiting for {waiting} to answer.</p>
      ) : (
        <p>
          After that, {waiting} {approvers.length > 1 ? "say" : "says"} whether it still holds.
        </p>
      )}
    </section>
  )
}

/**
 * What a change means here, to write or to correct. Somebody else may write it,
 * or a newer change take it away, while this one is being written: the form
 * stays, and with it what was typed. `revision` is the change its writer has
 * read; the server refuses a note about an older one, and one that would
 * replace a note which is not on the page yet.
 */
function ExplainImpact({
  question,
  revision,
  onSend,
  onDone,
}: {
  question: Question
  revision: string
  /** Gets the note as it is sent, so the page knows it for the reader's own when it comes back */
  onSend: (note: string) => void
  onDone: (free: FreeFocus) => void
}) {
  const explain = useExplainImpact()
  const id = useId()
  const box = useRef<HTMLTextAreaElement>(null)
  const [typed, setTyped] = useState<string>()
  /** The note that was there when its writer began to type */
  const [from, setFrom] = useState("")
  const [checked, setChecked] = useState(false)
  // Open while there is no explanation, and folded away once the one saved here is on the page
  const [open, setOpen] = useState(!question.note)
  const [saved, setSaved] = useState(false)
  if (!question.note && !open) setOpen(true)
  if (question.note && saved) {
    setSaved(false)
    setTyped(undefined)
    setChecked(false)
    setOpen(false)
  }
  const stored = question.note ?? ""
  const note = typed ?? stored
  const overtaken = typed !== undefined && !explain.isPending && stored !== from && stored !== note.trim()
  return (
    <div className="flex min-w-0 flex-col items-start gap-3">
      {question.note ? (
        <button
          type="button"
          aria-expanded={open}
          aria-controls={id}
          onClick={() => setOpen(!open)}
          className={`cursor-pointer rounded-sm text-left outline-none focus-visible:ring-3 focus-visible:ring-ring/80 ${linkClass}`}
        >
          Change the explanation
        </button>
      ) : null}
      <div id={id} hidden={!open} className="w-full max-w-xl">
        <ActForm
          label="What the change means here"
          submit="Save the explanation"
          pending={explain.isPending}
          onSubmit={() => {
            setChecked(true)
            const text = note.trim()
            if (!text) return
            onSend(text)
            return perform(explain, { id: question.id ?? 0, note: text, revision, note_sha256: question.note_sha256 }, (free) => {
              setSaved(true)
              onDone(free)
            })
          }}
        >
          <TextArea
            ref={box}
            label="What does the change mean here?"
            hint={`${question.note ? "" : "Nobody can answer before this is written. "}For example: only one number in the table changes.`}
            rows={2}
            value={note}
            onChange={(text) => {
              if (typed === undefined) setFrom(stored)
              setTyped(text)
            }}
            error={checked && !note.trim() ? "Write what the change means for this deliverable." : undefined}
          />
          <Overtaken
            theirs={overtaken ? stored : ""}
            onUse={() => {
              setTyped(undefined)
              box.current?.focus()
            }}
          />
        </ActForm>
      </div>
    </div>
  )
}

/** Whether the current version may go out, is out, or what is missing */
function PublishState({ gate, live, closed, onDone }: { gate: PublishGate; live: Live | undefined; closed: boolean; onDone: (free: FreeFocus) => void }) {
  const report = useReportPublished(gate.deliverable ?? "")
  const reasons = otherReasons(gate)
  const older = live && gate.version && live.version && live.version !== gate.version
  return (
    <>
      {gate.published && live ? (
        <p>
          Live since <Moment value={live.at} />.
        </p>
      ) : older ? (
        <p>
          {asSentence(versionLabel(live.version), "")} is live, not this one. Publish {versionLabel(gate.version)} when it is ready.
        </p>
      ) : null}
      {reasons.length && !closed ? (
        <ul className="list-disc pl-5">
          {reasons.map((r) => (
            <li key={r}>{r}</li>
          ))}
        </ul>
      ) : null}
      {gate.allowed && !gate.published && !closed ? (
        <div className="flex flex-col items-start gap-2">
          <p>This version may go out. Publish it where people find it, then say so here.</p>
          <TwoStepButton
            subject={gate.version}
            confirm={`${asSentence(versionLabel(gate.version), "")} of ${gate.name} is live now`}
            onConfirm={() => perform(report, gate.version ?? "", onDone)}
          >
            Report as published
          </TwoStepButton>
        </div>
      ) : null}
    </>
  )
}

/** The versions before the current one, each with the sign-offs it had */
function Earlier({ deliverable, versions }: { deliverable: string; versions: DeliverableVersion[] }) {
  return (
    <LazyDetails title="Earlier versions" count={versions.length}>
      {() => (
        <ol className="flex flex-col gap-4">
          {versions.map((v) => (
            <EarlierVersion key={v.revision} deliverable={deliverable} version={v} />
          ))}
        </ol>
      )}
    </LazyDetails>
  )
}

function EarlierVersion({ deliverable, version }: { deliverable: string; version: DeliverableVersion }) {
  const who = useWho()
  const gate = useVersionGate(deliverable, version.revision ?? "")
  const decided = (gate.data?.sign_offs ?? []).filter((a) => a.resolved_at)
  return (
    <li className="flex min-w-0 flex-col gap-1">
      <p>
        <span className="font-medium">{asSentence(versionLabel(version.revision), "")}</span> by {who(version.created_by ?? "")}, <Moment value={version.created_at} />
        {version.url ? (
          <>
            {" · "}
            <WebLink href={version.url}>Open it</WebLink>
          </>
        ) : null}
      </p>
      {version.note ? <p className="whitespace-pre-line">{version.note}</p> : null}
      {decided.map((a) => (
        <p key={a.id} className="text-text-primary/75">
          {roleLabel(a.required_role ?? "")}: {who(a.resolving_actor ?? "")} {a.state === "approved" ? "approved it" : a.state === "rejected" ? "turned it down" : "asked for changes"},{" "}
          <Moment value={a.resolved_at} />. It covers this version only.
        </p>
      ))}
      {version.ref ? <ExactId id={version.ref} /> : null}
    </li>
  )
}
