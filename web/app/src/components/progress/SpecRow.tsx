import { type MouseEvent, type ReactNode, memo, useEffect, useId, useRef, useState } from "react"
import { cn } from "cn"
import { type ProgressActs, type ProgressOffer, type ProgressPlan, type ProgressSpec, type ProgressTask, type Touches, rowId } from "@/api/progress"
import { AppLink, RefLink, linkClass } from "@/components/view/app-link"
import { Refusal } from "@/components/view/refusal"
import { TwoStepButton } from "@/components/view/two-step-button"
import { HttpError } from "@/api/queries"
import { useAsRead } from "@/hooks/use-as-read"
import { asSentence } from "@/lib/sentence"
import { type Cell, CellStrip } from "./CellStrip"
import { StateLabel } from "./StateLabel"
import { STALL_TONE, TASK_FILL, planLineId, sectionState } from "./states"

/**
 * One spec, or one user story, which has no buttons of its own: its reference, title, a cell per requirement, what moves it next
 * and its buttons, with its plans and requirements under it when open (WL-REQ-1336).
 * Clicking the row anywhere but a link or a button opens it.
 */
export const SpecRow = memo(function SpecRow({
  projectId,
  spec,
  open,
  touch,
  touches,
  acts,
  loading,
  onToggle,
  onGoToPlan,
}: {
  projectId: string
  spec: ProgressSpec
  open: boolean
  /** How often a live update has changed this spec */
  touch?: number
  /** The same for the tasks, given to an open row only */
  touches?: Touches
  acts: ProgressActs
  /** The page still shows an older copy than the one it is loading */
  loading: boolean
  onToggle: (id: string) => void
  onGoToPlan: (spec: ProgressSpec, plan: string) => void
}) {
  // What the last act came to, when the row itself does not show it
  const [note, setNote] = useState<ReactNode>()
  const { toggleButton, keepFocus } = useKeptFocus(spec)
  const accept = useAccept(spec.acts, loading, (read) => acts.accept(spec.doc ?? 0, spec.doc ?? 0, read))
  const { doc = 0, ref = "", title = "", counts, sections, planning_task: planning } = spec
  const id = rowId(spec)
  const name = ref || title
  const detailId = `d-${id}`

  const cells = (sections ?? []).map((section, index): Cell => {
    const plans = section.plans ?? []
    const label = [`${section.rule} ${section.heading}`, sectionState(section.state).label, plans.join(", ")].filter(Boolean).join(" · ")
    return {
      key: section.anchor || String(index),
      label,
      className: sectionState(section.state).fill,
      detail:
        section.rule || plans.length > 0 ? (
          <span className="flex flex-col items-start gap-1">
            {section.rule ? <AppLink href={section.url || `/${section.rule}`}>Open {section.rule}</AppLink> : null}
            {plans.map((plan) => (
              <a
                key={plan}
                href={`#${planLineId(id, plan)}`}
                className={linkClass}
                onClick={(event) => {
                  event.preventDefault()
                  onGoToPlan(spec, plan)
                }}
              >
                Go to {plan}
              </a>
            ))}
          </span>
        ) : undefined,
    }
  })

  const buttons: Record<string, { label: string; confirm: string; send: () => Promise<unknown> }> = {
    accept: { label: "Accept", confirm: `Accept ${ref}`, send: accept },
    plan: { label: "Plan", confirm: `Create a planning task for ${ref}`, send: () => acts.plan(doc) },
    rally: {
      label: "Rally",
      confirm: `Add ${ref} to the rally`,
      send: async () => {
        const { added = 0 } = await acts.rally(doc)
        setNote(added > 0 ? `Added ${added} ${added === 1 ? "task" : "tasks"} to the rally.` : "Nothing left to add to the rally.")
      },
    },
    review: reviewButton(projectId, ref, setNote, () => acts.review(doc, doc)),
  }

  function onClick(event: MouseEvent<HTMLElement>) {
    const target = event.target as Element
    // A pinned tip's clicks reach here through React though it is drawn elsewhere
    if (!event.currentTarget.contains(target) || target.closest("a, button, [role=group]")) return
    if (window.getSelection()?.isCollapsed === false) return
    onToggle(id)
  }

  return (
    <li className="col-span-full grid grid-cols-subgrid border-t border-border first:border-t-0">
      <div
        onClick={onClick}
        className="relative col-span-full grid cursor-pointer grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-2 py-2.5 hover:bg-secondary/40 lg:grid-cols-subgrid lg:items-start"
      >
        {touch ? (
          <span key={touch} aria-hidden="true" className="pointer-events-none absolute inset-y-0 -left-3 w-0.75 animate-flash rounded-full bg-primary motion-reduce:animate-flash-still dark:bg-highlight" />
        ) : null}
        <span className="flex items-baseline gap-2">
          <button
            ref={toggleButton}
            type="button"
            aria-expanded={open}
            aria-controls={detailId}
            aria-label={`Plans and requirements of ${name}`}
            onClick={() => onToggle(id)}
            className="cursor-pointer rounded-sm px-1 outline-none focus-visible:ring-3 focus-visible:ring-ring/80"
          >
            <span aria-hidden="true" className={cn("inline-block transition-transform motion-reduce:transition-none", open && "rotate-90")}>
              ›
            </span>
          </button>
          {ref ? <DocLink refId={ref} href={spec.url} title={title} /> : null}
        </span>
        <span className="min-w-0 wrap-anywhere">{title}</span>
        <div className="col-span-full min-w-0 pt-0.5 lg:col-span-1">
          <CellStrip label={`Requirements of ${name}`} cells={cells} />
        </div>
        <div className="col-span-full min-w-0 text-text-primary/75 lg:col-span-1">
          <span className="wrap-anywhere">{asSentence(spec.next?.text ?? "")}</span>{" "}
          {counts && counts.length > 0 ? (
            <span className="block">
              {counts.map(({ state = "", count }, index) => (
                <span key={state}>
                  {index > 0 ? " · " : null}
                  <span className={STALL_TONE[state]}>
                    {count} {state.replaceAll("_", " ")}
                  </span>
                </span>
              ))}
            </span>
          ) : null}
        </div>
        <div className="col-span-full flex flex-wrap items-start gap-1.5 lg:col-span-1 lg:justify-end">
          {planning ? <AppLink href={`/tasks/${planning}`}>Planning: {planning}</AppLink> : null}
          <Offers offers={spec.acts} buttons={buttons} setNote={setNote} onSettled={keepFocus} />
        </div>
        <Note>{note}</Note>
      </div>
      <div id={detailId} hidden={!open} className="col-span-full flex min-w-0 flex-col gap-4 pt-1 pb-5 lg:pl-6">
        {open ? <Detail projectId={projectId} spec={spec} touches={touches} acts={acts} loading={loading} keepFocus={keepFocus} /> : null}
      </div>
    </li>
  )
})

/**
 * Accept on a document whose text is read on its own page. It sends what the
 * row offered first (`useAsRead`), until a refusal has said what changed since.
 */
function useAccept(offers: ProgressOffer[] | null | undefined, loading: boolean, send: (read?: ProgressOffer) => Promise<unknown>) {
  const offer = offers?.find(({ act }) => act === "accept")
  const [read, takeNewest] = useAsRead(offer, loading || !offer)
  return async () => {
    try {
      await send(read)
    } catch (error) {
      if (error instanceof HttpError && error.changed) takeNewest()
      throw error
    }
  }
}

/**
 * An act that succeeds usually takes its own button away, and the keyboard's
 * place with it. When the row's next version does, the focus goes to the
 * row's first button.
 */
function useKeptFocus(spec: ProgressSpec) {
  const toggleButton = useRef<HTMLButtonElement>(null)
  const actedAt = useRef(0)
  useEffect(() => {
    if (Date.now() - actedAt.current > 5_000 || document.activeElement !== document.body) return
    actedAt.current = 0
    toggleButton.current?.focus({ preventScroll: true })
  }, [spec])
  const keepFocus = () => {
    actedAt.current = Date.now()
  }
  return { toggleButton, keepFocus }
}

function DocLink({ refId, href, title }: { refId: string; href?: string; title?: string }) {
  return (
    <AppLink href={href || `/${refId}`} title={`${refId} · ${title ?? ""}`} className="font-medium whitespace-nowrap">
      {refId}
    </AppLink>
  )
}

/** On a line of its own, so it moves nothing beside it. Always there, since a live region has to be before it can speak. */
function Note({ children }: { children: ReactNode }) {
  return (
    <span role="status" className="col-span-full basis-full text-text-primary/75 empty:absolute sm:text-right">
      {children}
    </span>
  )
}

function reviewButton(projectId: string, ref: string, setNote: (note: ReactNode) => void, open: () => ReturnType<ProgressActs["review"]>) {
  return {
    label: "Review",
    confirm: `Request review for ${ref}`,
    send: async () => {
      const { id } = await open()
      setNote(
        <>
          Opened{" "}
          <AppLink href={`/projects/${projectId}/reviews/${id}`}>
            review {id}
          </AppLink>
          .
        </>,
      )
    },
  }
}

/**
 * The acts the server offers, each a two-step button, refused ones with their
 * reason and, where the reader can see to it, a link to its page. What came of
 * one goes in the row's note, which outlives a button that the next read takes
 * away.
 */
function Offers({
  offers,
  buttons,
  setNote,
  onSettled,
}: {
  offers?: ProgressOffer[]
  buttons: Record<string, { label: string; confirm: string; send: () => Promise<unknown> }>
  setNote: (note: ReactNode) => void
  onSettled?: () => void
}) {
  const id = useId()
  return (offers ?? []).map(({ act = "", reason, link }) => {
    const button = buttons[act]
    if (!button) return null
    const twoStep = (
      <TwoStepButton
        key={act}
        size="xs"
        variant="outline"
        overlay
        confirm={button.confirm}
        disabledReason={reason}
        reasonId={link ? `${id}-${act}` : undefined}
        onConfirm={async () => {
          setNote(undefined)
          try {
            await button.send()
          } catch (error) {
            setNote(<Refusal error={error as Error} onDismiss={() => setNote(undefined)} />)
          }
          onSettled?.()
        }}
      >
        {button.label}
      </TwoStepButton>
    )
    if (!reason) return twoStep
    return link ? (
      <span key={act} className="inline-flex flex-wrap items-center gap-x-1.5">
        {twoStep}
        <AppLink id={`${id}-${act}`} href={link.url ?? ""} title={reason} className="text-13">
          {link.text}
        </AppLink>
      </span>
    ) : (
      // Where the button prints its reason, the two have a line to themselves
      <span key={act} className="max-sm:w-full">
        {twoStep}
      </span>
    )
  })
}

function Detail({ projectId, spec, touches, acts, loading, keepFocus }: { projectId: string; spec: ProgressSpec; touches?: Touches; acts: ProgressActs; loading: boolean; keepFocus: () => void }) {
  const { doc, plans, sections } = spec
  const name = spec.ref || spec.title
  return (
    <>
      {plans && plans.length > 0 ? (
        <ul aria-label={`Plans covering ${name}`} className="flex flex-col">
          {plans.map((plan) => (
            <PlanLine key={plan.doc} projectId={projectId} spec={spec} plan={plan} touches={touches} acts={acts} loading={loading} keepFocus={keepFocus} />
          ))}
        </ul>
      ) : (
        <p className="text-text-primary/75">{doc ? "No plan covers this spec." : sections?.length ? "No plan covers these requirements." : "No requirement builds this user story."}</p>
      )}
      {sections && sections.length > 0 ? (
        <div role="region" aria-label={`Requirements of ${name}, table`} tabIndex={0} className="max-w-full overflow-x-auto outline-none focus-visible:ring-3 focus-visible:ring-ring/80">
          <table className="w-full min-w-md border-collapse text-left">
            <thead>
              <tr className="text-text-primary/60">
                {["Requirement", "Heading", "State", "Plans"].map((name) => (
                  <th key={name} scope="col" className="py-1 pr-4 font-normal">
                    {name}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {sections.map((section, index) => (
                <tr key={section.anchor || index} className="align-top">
                  <td className="py-0.75 pr-4 whitespace-nowrap tabular-nums">
                    <RefLink refId={section.rule ?? ""} href={section.url} />
                  </td>
                  <td className="min-w-40 py-0.75 pr-4 wrap-break-word">{section.heading}</td>
                  <td className="py-0.75 pr-4 whitespace-nowrap">
                    <StateLabel state={section.state} />
                  </td>
                  <td className="py-0.75 text-text-primary/75">{(section.plans ?? []).join(", ")}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
    </>
  )
}

/** One covering plan: what it is, what it comes after, its state, a cell per task and its buttons */
function PlanLine({
  projectId,
  spec,
  plan,
  touches,
  acts,
  loading,
  keepFocus,
}: {
  projectId: string
  spec: ProgressSpec
  plan: ProgressPlan
  touches?: Touches
  acts: ProgressActs
  loading: boolean
  keepFocus: () => void
}) {
  const [note, setNote] = useState<ReactNode>()
  const { doc = 0, ref = "", requires } = plan
  const specDoc = spec.doc ?? 0
  const accept = useAccept(plan.acts, loading, (read) => acts.accept(specDoc, doc, read))
  return (
    <li id={planLineId(rowId(spec), ref)} className="relative flex scroll-mt-40 flex-wrap items-center gap-x-3 gap-y-1.5 py-1.5">
      <DocLink refId={ref} href={plan.url} title={plan.title} />
      <span className="min-w-0 wrap-anywhere">{plan.title}</span>
      {requires && requires.length > 0 ? <span className="text-text-primary/75">after {requires.join(", ")}</span> : null}
      <StateLabel state={plan.state} />
      {plan.state === "no_record" ? (
        <span className="text-text-primary/75">no tasks minted</span>
      ) : (
        <>
          <CellStrip label={`Tasks of ${ref}`} cells={(plan.tasks ?? []).map((task) => taskCell(task, touches, (merge) => acts.merge(specDoc, task.id ?? "", merge)))} />
          <span className="text-text-primary/75">
            {plan.landed} landed · {plan.open} open
          </span>
        </>
      )}
      <span className="flex flex-wrap items-center gap-1.5 sm:ml-auto sm:justify-end">
        <Offers
          offers={plan.acts}
          setNote={setNote}
          onSettled={keepFocus}
          buttons={{
            accept: { label: "Accept", confirm: `Accept ${ref}`, send: accept },
            review: reviewButton(projectId, ref, setNote, () => acts.review(specDoc, doc)),
          }}
        />
      </span>
      <Note>{note}</Note>
    </li>
  )
}

function taskCell(task: ProgressTask, touches: Touches | undefined, onMerge: (merge: NonNullable<ProgressTask["merge"]>) => Promise<unknown>): Cell {
  const { id = "", title, position, pr, pr_url: prUrl, merge } = task
  return {
    key: id,
    label: [id, title, position].filter(Boolean).join(" · "),
    className: TASK_FILL[task.class ?? ""] ?? "border-divider-line/70",
    touch: touches?.[id],
    detail: (
      <span className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <AppLink href={`/tasks/${id}`}>Open {id}</AppLink>
        {pr && prUrl ? (
          <a href={prUrl} className={linkClass}>
            PR #{pr}
          </a>
        ) : null}
        {merge ? (
          <TwoStepButton
            size="sm"
            confirm={merge.queue ? `Queue PR #${merge.number} for merge` : `Merge PR #${merge.number}`}
            disabledReason={merge.reason}
            reasonId={merge.reason ? `merge-${id}-reason` : undefined}
            onConfirm={() => onMerge(merge)}
          >
            {merge.queue ? "Queue for merge" : "Merge"}
          </TwoStepButton>
        ) : null}
        {merge?.reason ? (
          <span id={`merge-${id}-reason`} className="basis-full text-text-primary/75">
            {merge.reason}
          </span>
        ) : null}
      </span>
    ),
  }
}
