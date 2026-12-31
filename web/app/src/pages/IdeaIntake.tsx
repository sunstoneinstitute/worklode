import { useCallback, useEffect, useRef, useState } from "react"
import { Link, useNavigate, useParams } from "@tanstack/react-router"
import { perform, serverErrors, useAddIdeaSource, useCandidate, useChangeProposal } from "@/api/intake"
import { useDeleteDocument, useDeleteIdea, useShareIdea, useUpdateDocument } from "@/api/mutations"
import { HttpError, useIdea, useIdeaSources, useLitmusTests, useMe, usePreResearch, useProjects } from "@/api/queries"
import type { Idea, ProjectDocument } from "@/api/types"
import { SOURCE_COLUMNS } from "@/components/DocumentList"
import { IdeaForm, type IdeaFormHandle } from "@/components/IdeaForm"
import { SHARE_IDEA_CONFIRM } from "@/components/IdeaList"
import { FactList, Quote } from "@/components/investigation/DossierSignOffs"
import { IntakeNext } from "@/components/investigation/IntakeNext"
import { LaunchFields, LaunchSummary } from "@/components/investigation/LaunchFields"
import { Moment } from "@/components/investigation/Moment"
import { NextStep, type NextStepHandle } from "@/components/investigation/NextStep"
import { StagePath } from "@/components/investigation/StagePath"
import { WebLink, WithLinks } from "@/components/investigation/WebLink"
import { ActForm, TextField, sent } from "@/components/investigation/fields"
import { useNames } from "@/components/investigation/people"
import { Button } from "@/components/ui/button"
import { ConfirmDialog } from "@/components/ui/confirm-dialog"
import { DataTable } from "@/components/ui/data-table"
import { SidePanel, SidePanelTitle } from "@/components/ui/side-panel"
import { RefLink, linkClass } from "@/components/view/app-link"
import { Chip } from "@/components/view/chip"
import { Disclosure, Empty, Fact, Page, QueryPage, QueryPart, Section } from "@/components/view/page"
import { TwoStepButton } from "@/components/view/two-step-button"
import { STORY_TYPE_OPTIONS } from "@/lib/content-types"
import { takeLostFocus } from "@/lib/focus"
import { type Candidate, adopterOf, decisionNote, isEarlierRound } from "@/lib/intake"
import { type LaunchProposal, type WayStage, checkPlan, formatDay, roleLabel } from "@/lib/investigation"

// Same outlined style as the tables' toolbar buttons
const OUTLINED_BUTTON =
  "rounded-full border border-text-primary bg-transparent px-4 text-text-primary hover:bg-text-primary hover:text-background dark:hover:border-highlight dark:hover:bg-highlight dark:hover:text-text-dark"

const PHASES: Record<string, { stage: WayStage; label: string }> = {
  idea: { stage: "discovery", label: "Shared idea" },
  selection: { stage: "selection", label: "In Selection" },
  editorial: { stage: "editorial", label: "In Editorial Evaluation" },
  promoted: { stage: "editorial", label: "Became a project" },
  killed: { stage: "selection", label: "Stopped" },
}

/**
 * One idea's dossier (WL-REQ-1807, WL-REQ-1609): what happens next and the
 * act itself on top, then everything an approver reads. A private idea shows
 * its pitch and Share only, and asks for nothing else.
 */
export function IdeaIntake() {
  const { ideaId } = useParams({ from: "/ideas/$ideaId/intake" })
  const idea = useIdea(ideaId)
  return (
    <div className="min-h-screen bg-background pt-13 lg:pt-19">
      <QueryPage query={idea} noun="the idea">
        {(data) => <Dossier idea={data} />}
      </QueryPage>
    </div>
  )
}

function Dossier({ idea }: { idea: Idea }) {
  const me = useMe().id
  const name = useNames()
  const shared = idea.status === "intake"
  const candidate = useCandidate(shared ? (idea.task ?? "") : "")
  const next = useRef<NextStepHandle>(null)
  const [justShared, setJustShared] = useState(false)
  const mine = idea.author === me
  const c = candidate.data
  // Read together with the version people sign off, so the two always agree
  const shown = c?.idea ?? idea
  // Undefined until it is known: the findings and sources wait for it
  const version = c?.revision ?? (candidate.isError ? "" : undefined)
  const adopted = !!c && adopterOf(c) === me
  const signing = c?.step === "sign_off"
  const phase = PHASES[c?.phase ?? ""]
  const finished = c?.step === "done"
  const storyType = STORY_TYPE_OPTIONS.find((option) => option.value === shown.story_type)
  // Where the idea stands is read once it is shared, and the focus goes there then
  useEffect(() => {
    if (!justShared || !c) return
    setJustShared(false)
    if (document.activeElement === document.body) next.current?.focus()
  }, [justShared, c])

  return (
    <Page
      title={shown.title || "Untitled idea"}
      tabTitle={shown.title}
      chips={
        <>
          {shared ? phase ? <Chip tone={c?.phase === "promoted" ? "good" : "neutral"}>{c?.refusal ? (c.refusal.parked ? "Parked" : "Sent back") : phase.label}</Chip> : null : <Chip tone="info">Private</Chip>}
          {storyType ? <Chip>{storyType.label}</Chip> : null}
        </>
      }
      meta={
        <>
          <Fact label="Written by">{name(idea.author ?? "")}</Fact>
          <Fact label="Submitted">{idea.submitted ? formatDay(idea.submitted) : ""}</Fact>
          <Fact label="Adopted by">{c && adopterOf(c) ? name(adopterOf(c)) : ""}</Fact>
          <Fact label="Intake task">{idea.task ? <RefLink refId={idea.task} /> : ""}</Fact>
        </>
      }
    >
      {shared ? (
        <QueryPart query={candidate} noun="where this idea stands">
          {(data) => (
            <>
              <StagePath current={PHASES[data.phase ?? ""]?.stage ?? "discovery"} finished={data.phase === "promoted"} stopped={data.phase === "killed"} />
              <IntakeNext ref={next} candidate={data} onDone={(free) => next.current?.focus(free)} />
            </>
          )}
        </QueryPart>
      ) : (
        <PrivateIdea idea={idea} onShared={() => setJustShared(true)} />
      )}

      <Pitch idea={shown} canEdit={mine && !finished} signing={signing} />
      {shared ? (
        <>
          {shown.proposal ? <Plan idea={shown} candidate={c} /> : null}
          <LitmusTests ideaId={idea.id ?? ""} version={version} candidate={c} />
          <PreResearch ideaId={idea.id ?? ""} version={version} candidate={c} />
          <Sources idea={shown} version={version} canChange={!!c && !finished} finished={finished} signing={signing} />
          {c ? <History candidate={c} /> : null}
        </>
      ) : null}
      {/* The step, not the phase: adopting an idea takes it into Selection, which starts later */}
      {["adopt", "start_selection"].includes(c?.step ?? "") && (mine || adopted) ? <DeleteIdea idea={idea} /> : null}
    </Page>
  )
}

/** Shown instead of everything intake-side while the idea is private (WL-REQ-1807) */
function PrivateIdea({ idea, onShared }: { idea: Idea; onShared: () => void }) {
  const share = useShareIdea()
  const [confirming, setConfirming] = useState(false)
  return (
    <NextStep title="Share this idea when it is ready" mine>
      <p>Only you can see it now. Once shared, everyone can read it and someone can adopt it and take it further.</p>
      <div>
        <Button disabled={share.isPending} onClick={() => setConfirming(true)} className="px-4">
          Share
        </Button>
      </div>
      <ConfirmDialog open={confirming} message={SHARE_IDEA_CONFIRM} onConfirm={() => void sent(share.mutateAsync(idea.id ?? "").then(onShared))} onOpenChange={setConfirming} />
    </NextStep>
  )
}

/** What any change to the dossier does while the two sign-offs are open */
const ASKED_AGAIN = "An Editor and the Science Lead are deciding on this idea. A change makes a new version, and both approvals are asked for again."

/** The pitch in full; its author edits it in a side panel */
function Pitch({ idea, canEdit, signing }: { idea: Idea; canEdit: boolean; signing: boolean }) {
  const [editing, setEditing] = useState(false)
  const form = useRef<IdeaFormHandle>(null)
  return (
    <Section
      title="Pitch"
      actions={
        canEdit ? (
          <Button variant="outline" size="sm" onClick={() => setEditing(true)} className={OUTLINED_BUTTON}>
            Edit pitch
          </Button>
        ) : null
      }
    >
      <p className="rounded-card bg-surface p-5 text-base whitespace-pre-line wrap-anywhere">{idea.body || "No pitch text yet."}</p>
      {/* An open form stays, with what was typed, when the idea ends meanwhile: the server says why it saves nothing */}
      {canEdit || editing ? (
        <SidePanel
          open={editing}
          onOpenChange={(open) => {
            if (open) return
            if (form.current) form.current.requestClose()
            else setEditing(false)
          }}
        >
          <IdeaForm
            ref={form}
            idea={idea}
            heading={(text) => (
              <>
                <SidePanelTitle>{text}</SidePanelTitle>
                {signing ? <p className="text-sm">{ASKED_AGAIN}</p> : null}
              </>
            )}
            onDone={() => setEditing(false)}
            onClose={() => setEditing(false)}
          />
        </SidePanel>
      ) : null}
    </Section>
  )
}

/** The project the idea becomes. The adopter can still change it while the two approvers decide, and after one of them sent it back. */
function Plan({ idea, candidate }: { idea: Idea; candidate: Candidate | undefined }) {
  const me = useMe().id
  const [editing, setEditing] = useState(false)
  const canEdit = candidate?.phase === "editorial" && adopterOf(candidate) === me
  return (
    <Section
      title="Project plan"
      actions={
        canEdit && !editing ? (
          <Button variant="outline" size="sm" onClick={() => setEditing(true)} className={OUTLINED_BUTTON}>
            Change the plan
          </Button>
        ) : null
      }
    >
      {candidate && editing ? (
        <PlanForm task={candidate.task?.id ?? ""} proposal={idea.proposal ?? {}} signing={candidate.step === "sign_off"} onClose={() => setEditing(false)} />
      ) : (
        <LaunchSummary plan={idea.proposal ?? {}} />
      )}
    </Section>
  )
}

function PlanForm({ task, proposal, signing, onClose }: { task: string; proposal: LaunchProposal; signing: boolean; onClose: () => void }) {
  const change = useChangeProposal(task)
  const projects = useProjects()
  const taken = (projects.data ?? []).map((p) => p.key ?? "")
  const [plan, setPlan] = useState(proposal)
  const [checked, setChecked] = useState(false)
  return (
    <ActForm
      label="Change the project plan"
      submit="Save the plan"
      pending={change.isPending}
      error={change.error}
      onSubmit={() => {
        setChecked(true)
        return Object.keys(checkPlan(plan, taken)).length === 0 ? perform(change, plan, onClose) : undefined
      }}
      extra={
        <Button type="button" variant="outline" className="px-4" onClick={onClose}>
          Cancel
        </Button>
      }
    >
      <p>Saving makes a new version of the dossier{signing ? ", and approvals already given stop counting" : ""}.</p>
      <LaunchFields plan={plan} onChange={setPlan} errors={checked ? { ...serverErrors(change.error), ...checkPlan(plan, taken) } : {}} />
    </ActForm>
  )
}

/** The newest litmus test in full; older ones folded away */
function LitmusTests({ ideaId, version, candidate }: { ideaId: string; version: string | undefined; candidate: Candidate | undefined }) {
  const tests = useLitmusTests(ideaId, version)
  return (
    <Section title="Litmus test">
      <QueryPart query={tests} noun="the litmus tests">
        {([newest, ...older]) =>
          newest ? (
            <>
              <LitmusTest test={newest} earlier={isEarlierRound(newest.round, candidate)} />
              {older.length ? (
                <Disclosure title="Earlier litmus tests" count={older.length}>
                  {older.map((test) => (
                    <LitmusTest key={test.id} test={test} earlier={isEarlierRound(test.round, candidate)} />
                  ))}
                </Disclosure>
              ) : null}
            </>
          ) : (
            <Empty>No litmus test yet. The person who adopts the idea adds its result.</Empty>
          )
        }
      </QueryPart>
    </Section>
  )
}

/** When something was found, and that it belongs to a round Editorial Evaluation sent back */
function Found({ on, earlier }: { on: string | undefined; earlier: boolean }) {
  return (
    <p className="flex flex-wrap items-center gap-x-3 gap-y-1 text-13 text-text-primary/75">
      {on ? formatDay(on) : "No date"}
      {earlier ? <Chip>From an earlier round</Chip> : null}
    </p>
  )
}

function LitmusTest({ test, earlier }: { test: NonNullable<ReturnType<typeof useLitmusTests>["data"]>[number]; earlier: boolean }) {
  return (
    <article aria-label={test.date ? `Litmus test of ${formatDay(test.date)}` : "Litmus test"} className="flex flex-col gap-3 rounded-card bg-surface p-5">
      <Found on={test.date} earlier={earlier} />
      <p className="text-base whitespace-pre-line wrap-anywhere">{test.summary || "No summary."}</p>
      {test.recommendations?.length ? (
        <>
          <h3 className="font-medium">Recommendations</h3>
          <ul className="list-disc space-y-1 pl-5">
            {test.recommendations.map((recommendation) => (
              <li key={recommendation}>{recommendation}</li>
            ))}
          </ul>
        </>
      ) : null}
    </article>
  )
}

function PreResearch({ ideaId, version, candidate }: { ideaId: string; version: string | undefined; candidate: Candidate | undefined }) {
  const research = usePreResearch(ideaId, version)
  return (
    <Section title="Pre-research">
      <QueryPart query={research} noun="the pre-research">
        {({ findings, date, round }) =>
          findings?.length ? (
            <div className="flex flex-col gap-3 rounded-card bg-surface p-5">
              <Found on={date} earlier={isEarlierRound(round, candidate)} />
              <ul className="list-disc space-y-2 pl-5 text-base wrap-anywhere">
                {findings.map((finding) => (
                  <li key={finding}>
                    <WithLinks>{finding}</WithLinks>
                  </li>
                ))}
              </ul>
            </div>
          ) : (
            <Empty>No pre-research yet. It opens when Gate 1 is answered yes.</Empty>
          )
        }
      </QueryPart>
    </Section>
  )
}

// Module-level so DataTable gets a stable function (see TaskList)
function getSourceId(source: ProjectDocument) {
  return source.id ?? ""
}

interface SourcesProps {
  idea: Idea
  version: string | undefined
  canChange: boolean
  finished: boolean
  signing: boolean
}

/** The idea's sources: the Documents page's Sources columns and actions, or a plain list once the dossier is closed */
function Sources({ idea, version, canChange, finished, signing }: SourcesProps) {
  const sources = useIdeaSources(idea.id ?? "", version)
  const updateMutate = useUpdateDocument().mutate
  const deleteMutate = useDeleteDocument().mutate
  const onUpdateRow = useCallback((id: string, patch: Partial<ProjectDocument>) => updateMutate({ id, patch }), [updateMutate])
  const onRemoveRow = useCallback((id: string) => deleteMutate(id), [deleteMutate])
  const [adding, setAdding] = useState<"" | "yes" | "closed">("")

  // A form that is open stays: the server says why it adds nothing any more
  if (!canChange && adding !== "yes") {
    return (
      <Section title="Sources">
        <QueryPart query={sources} noun="the sources">
          {(rows) =>
            rows.length ? (
              <ul className="flex flex-col gap-2 rounded-card bg-surface p-5">
                {rows.map((s) => (
                  <li key={s.id}>
                    <WebLink href={s.url}>{s.name}</WebLink>
                    {s.source ? <span className="text-text-primary/75"> ({s.source})</span> : null}
                  </li>
                ))}
              </ul>
            ) : (
              <Empty>{finished ? "No sources were added." : "No sources yet."}</Empty>
            )
          }
        </QueryPart>
      </Section>
    )
  }

  return (
    <QueryPart query={sources} noun="the sources">
      {(rows) => (
        <section aria-label="Sources" className="flex min-w-0 flex-col gap-3">
          {signing ? <p>{ASKED_AGAIN}</p> : null}
          {adding === "yes" ? <AddSource ideaId={idea.id ?? ""} signing={signing} onClose={() => setAdding("closed")} /> : null}
          <DataTable
            stackOnPhones
            columns={SOURCE_COLUMNS}
            data={rows}
            getRowId={getSourceId}
            onUpdateRow={onUpdateRow}
            onRemoveRow={onRemoveRow}
            title="Sources"
            toolbarActions={
              adding === "yes" ? null : (
                // Closing the form puts the focus back where it came from
                <Button ref={adding === "closed" ? takeLostFocus : undefined} variant="outline" size="sm" onClick={() => setAdding("yes")} className={OUTLINED_BUTTON}>
                  Add source
                </Button>
              )
            }
          />
          {rows.length ? null : <Empty>No sources yet. Add the reports, datasets and people the idea builds on.</Empty>}
        </section>
      )}
    </QueryPart>
  )
}

/** A new source is part of the dossier from the moment it is there, so there is none before it says what it is */
function AddSource({ ideaId, signing, onClose }: { ideaId: string; signing: boolean; onClose: () => void }) {
  const add = useAddIdeaSource(ideaId)
  const [title, setTitle] = useState("")
  const [url, setUrl] = useState("")
  const [checked, setChecked] = useState(false)
  const box = useRef<HTMLDivElement>(null)
  useEffect(() => box.current?.querySelector("input")?.focus(), [])
  const empty = !title.trim() && !url.trim()
  const badUrl = !!url.trim() && !/^https?:\/\/\S+$/.test(url.trim())
  // Both are sent as typed: the server names a source without a title by its address,
  // and a refusal leaves the form as it is
  const send = () => add.mutateAsync({ name: title.trim(), url: url.trim(), type: "document", status: "draft" }).then(onClose)
  // What the server says about the words themselves goes with the field
  const refusal = add.error instanceof HttpError && add.error.status === 422 ? add.error.message : undefined
  return (
    <div ref={box} className="max-w-xl rounded-card bg-surface p-5">
      <ActForm
        label="Add a source"
        submit="Add the source"
        pending={add.isPending}
        // The two-step button shows its own refusal
        error={signing || refusal ? null : add.error}
        onSubmit={() => {
          setChecked(true)
          return empty || badUrl || signing ? undefined : send()
        }}
        act={
          signing ? (
            <TwoStepButton
              confirm="Add this source and ask for both approvals again"
              disabledReason={empty ? "give this source a title or an address" : badUrl ? "the link has to start with https://" : undefined}
              onConfirm={() =>
                send().catch((error: unknown) => {
                  if (!(error instanceof HttpError && error.status === 422)) throw error
                })
              }
            >
              Add the source
            </TwoStepButton>
          ) : undefined
        }
        extra={
          <Button type="button" variant="outline" className="px-4" onClick={onClose}>
            Cancel
          </Button>
        }
      >
        <TextField label="Title" hint="A report, a dataset or a person. A title or a link is enough." value={title} onChange={setTitle} error={checked && empty ? "Give this source a title or an address." : refusal} />
        <TextField label="Link" type="url" value={url} onChange={setUrl} error={badUrl && (checked || signing) ? "Paste the whole address, starting with https://" : undefined} />
      </ActForm>
    </div>
  )
}

const GATE_ANSWERS: Record<string, string> = {
  yes: "Yes",
  no: "No, not like this",
  unsure: "Not sure yet",
  accept: "Yes, make it a project",
  narrow: "Yes, with a narrower question",
  park: "Not now",
  stop: "No, stop here",
}

const APPROVAL_STATES: Record<string, string> = {
  approved: "approved it",
  rejected: "sent it back",
  changes_requested: "asked for changes",
}

/** Every answer and sign-off so far, newest first, and every change to the dossier */
function History({ candidate }: { candidate: Candidate }) {
  const name = useNames()
  const rounds = candidate.round ?? 1
  const decisions = [
    ...(candidate.gates ?? [])
      .filter((g) => g.decided_at)
      .map((g) => {
        const answer = g.answer?.picked?.[0] ?? g.answer?.value ?? ""
        return {
          key: `gate-${g.id}`,
          at: g.decided_at ?? "",
          text: `${name(g.decided_by ?? "")} answered ${g.group === "gate2" ? "Gate 2" : "Gate 1"}: ${GATE_ANSWERS[answer] ?? answer}`,
          note: g.answer?.notes ?? "",
        }
      }),
    ...(candidate.approvals ?? [])
      .filter((a) => a.resolved_at && APPROVAL_STATES[a.state ?? ""])
      .map((a) => ({
        key: `approval-${a.id}`,
        at: a.resolved_at ?? "",
        text: `${name(a.resolving_actor ?? "")} (${roleLabel(a.required_role ?? "")}) ${APPROVAL_STATES[a.state ?? ""]}`,
        note: decisionNote(a),
      })),
    // Every round of Selection after the first was asked for by the role that sent the idea back
    ...(candidate.facts ?? [])
      .filter((f) => f.type === "intake.selection_started")
      .slice(1 - rounds, rounds > 1 ? undefined : 0)
      .map((f) => ({ key: f.revision ?? "", at: f.at ?? "", text: `${name(f.actor ?? "")} asked for another round of Selection`, note: "" })),
    ...(candidate.facts ?? [])
      .filter((f) => f.type === "intake.parked")
      .map((f) => ({ key: f.revision ?? "", at: f.at ?? "", text: `${name(f.actor ?? "")} parked the idea`, note: f.reason ?? "" })),
    // Stop at Gate 2 is an answer above; closing an idea later is its own decision
    ...(candidate.ended && candidate.gates?.at(-1)?.answer?.picked?.[0] !== "stop"
      ? [{ key: "ended", at: candidate.ended.at ?? "", text: `${name(candidate.ended.by ?? "")} closed the idea`, note: candidate.ended.reason ?? "" }]
      : []),
  ].sort((a, b) => b.at.localeCompare(a.at))
  const facts = [...(candidate.facts ?? [])].reverse()

  return (
    <div>
      <Disclosure title="Decisions so far" count={decisions.length} open={decisions.length > 0}>
        {decisions.length ? (
          <ol className="flex flex-col gap-3">
            {decisions.map((d) => (
              <li key={d.key} className="flex flex-col gap-1.5">
                <p>
                  {d.text}{" "}
                  <span className="text-text-primary/75">
                    <Moment value={d.at} />
                  </span>
                </p>
                {d.note ? <Quote>{d.note}</Quote> : null}
              </li>
            ))}
          </ol>
        ) : (
          <Empty>Nothing has been decided yet.</Empty>
        )}
      </Disclosure>
      <Disclosure title="What changed" count={facts.length}>
        <FactList facts={facts} />
      </Disclosure>
    </div>
  )
}

/** Until Selection starts, the author or whoever adopted the idea can still take it away */
function DeleteIdea({ idea }: { idea: Idea }) {
  const remove = useDeleteIdea()
  const navigate = useNavigate()
  return (
    <div className="flex flex-col items-start gap-2 border-t border-divider-line/40 pt-5">
      <TwoStepButton
        variant="outline"
        confirm="Delete this idea for everyone"
        onConfirm={async () => {
          await remove.mutateAsync(idea.id ?? "")
          await navigate({ to: "/ideas" })
        }}
      >
        Delete this idea
      </TwoStepButton>
      <p className="text-13 text-text-primary/75">
        Possible until Selection starts. After that, what was found is kept. Back to <Link to="/intake" className={linkClass}>all shared ideas</Link>.
      </p>
    </div>
  )
}
