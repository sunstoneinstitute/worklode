import { useCallback, useEffect, useRef, useState } from "react"
import { useLocation, useNavigate, useParams, useSearch } from "@tanstack/react-router"
import { cn } from "cn"
import {
  type FeedStatus,
  type ProgressBy,
  type ProgressSlice,
  type ProgressSpec,
  type ProjectProgress as Progress,
  type RallyBand,
  progressRows,
  rowId,
  useProgress,
  useProgressActs,
  useProgressLive,
} from "@/api/progress"
import { useProject } from "@/api/queries"
import { SpecRow } from "@/components/progress/SpecRow"
import { StateSwatch } from "@/components/progress/StateLabel"
import { SECTION_STATES, planLineId, sectionState } from "@/components/progress/states"
import { AppLink, linkClass } from "@/components/view/app-link"
import { Empty, Page, QueryPage, Section } from "@/components/view/page"
import { choiceClass, switchClass } from "@/components/view/switch"
import { TwoStepButton } from "@/components/view/two-step-button"
import { shortProjectName } from "@/lib/words"
import { NotFound } from "@/pages/NotFound"

/** What the page groups its rows by (WL-REQ-1335) */
const GROUPS: Record<string, { label: string; meaning: string }> = {
  active: { label: "Active", meaning: "Accepted plans have open tasks." },
  planning: { label: "Needs planning", meaning: "Somebody has to write or accept a plan." },
  no_record: { label: "No execution record", meaning: "A plan is accepted but has no tasks. The work may be done all the same." },
  built: { label: "Built", meaning: "Nothing left to do." },
  no_requirements: { label: "No requirements", meaning: "Nothing in them to build, so the figures above leave them out." },
  no_user_story: { label: "No user story", meaning: "Requirements that refine no user story. The four figures above leave this row out." },
}

/**
 * A project's Progress page (WL-REQ-1334): how much of each spec, or of each
 * user story (WL-REQ-1844), is built and what moves it next. The server derives
 * every state and decides every button; the page only draws them and follows
 * the project's events (WL-REQ-1339). No figure on it is a percentage.
 */
export function ProjectProgress() {
  const { projectId } = useParams({ from: "/projects/$projectId/progress" })
  const by: ProgressBy = useSearch({ from: "/projects/$projectId/progress" }).by ?? "spec"
  const project = useProject(projectId)
  const progress = useProgress(projectId, by)
  // A project with no spec has no Progress page
  if (project.data?.has_specs === false) return <NotFound />
  return (
    <QueryPage query={progress} noun="this project's progress">
      {(data) => (
        <ProgressBody key={projectId} projectId={projectId} name={project.data?.name} by={by} data={data} settled={!progress.isFetching} waiting={progress.isPlaceholderData} />
      )}
    </QueryPage>
  )
}

function ProgressBody({
  projectId,
  name,
  by,
  data,
  settled,
  waiting,
}: {
  projectId: string
  name?: string
  by: ProgressBy
  data: Progress
  settled: boolean
  /** `data` is still the other view's */
  waiting: boolean
}) {
  // The feed starts once the view's first read has landed, so the read cannot overwrite what the feed brings
  const [ready, setReady] = useState<ProgressBy | undefined>(settled ? by : undefined)
  const live = settled ? by : ready === by ? ready : undefined
  if (ready !== live) setReady(live)
  const { status, touches, refresh } = useProgressLive(projectId, by, ready === by)
  const acts = useProgressActs(projectId, refresh)

  const list = useRef<HTMLDivElement>(null)
  const over = useRef(false)
  const groups = useSettledGroups(data, list, over)
  const { open, toggle, show } = useOpenRows(projectId)
  const goToPlan = useGoToPlan(data, open, show)

  return (
    <Page title="Progress" tabTitle={name ? `${shortProjectName(name)}: Progress` : "Progress"}>
      <div className="flex flex-col gap-3">
        <Band rally={data.rally} status={status} />
        <Tiles counts={data.counts} />
      </div>
      <RequirementBar bar={data.bar ?? []} />
      <nav aria-label="Rows" className={switchClass}>
        <AppLink href={`/projects/${projectId}/progress`} aria-current={by === "spec" || undefined} resetScroll={false} className={choiceClass}>
          By spec
        </AppLink>
        <AppLink href={`/projects/${projectId}/progress?by=userstory`} aria-current={by === "userstory" || undefined} resetScroll={false} className={choiceClass}>
          By user story
        </AppLink>
      </nav>
      <div
        ref={list}
        aria-busy={waiting || undefined}
        // One set of columns for every group, so their rows line up. The last,
        // for the buttons, has a fixed width: they come and go with the updates.
        className="grid grid-cols-1 gap-x-5 gap-y-8 lg:grid-cols-[auto_minmax(0,1.2fr)_minmax(0,1.4fr)_minmax(0,1fr)_--spacing(76)]"
        onPointerEnter={() => {
          over.current = true
        }}
        onPointerLeave={() => {
          over.current = false
        }}
      >
        {groups.length === 0 && by === "spec" ? <Empty>No spec in this project is current.</Empty> : null}
        {!waiting && by === "userstory" && groups.every(({ key }) => key === "no_user_story") ? <Empty>No user story in this project is accepted.</Empty> : null}
        {groups.map(({ key, rows }) => (
          <section key={key} aria-labelledby={`group-${key}`} className="col-span-full grid min-w-0 grid-cols-subgrid gap-y-2">
            <div className="col-span-full flex flex-wrap items-baseline gap-x-3">
              <h2 id={`group-${key}`} className="text-lg font-medium">
                {GROUPS[key]?.label ?? key} {key === "no_user_story" ? null : <span className="ml-1 text-sm font-normal text-text-primary/60">{rows.length}</span>}
              </h2>
              <p className="text-text-primary/75">{GROUPS[key]?.meaning}</p>
            </div>
            <ul className="col-span-full grid grid-cols-subgrid">
              {rows.map((row) => {
                const id = rowId(row)
                return (
                  <SpecRow
                    key={id}
                    projectId={projectId}
                    spec={row}
                    open={open.has(id)}
                    touch={touches[row.doc ?? 0]}
                    touches={open.has(id) ? touches : undefined}
                    acts={acts}
                    onToggle={toggle}
                    onGoToPlan={goToPlan}
                  />
                )
              })}
            </ul>
          </section>
        ))}
      </div>
      <RallyFooter draft={data.draft} acts={acts} />
    </Page>
  )
}

// --- above the rows ----------------------------------------------------------

/** The active rally, at one height whether or not there is one */
function Band({ rally, status }: { rally?: RallyBand; status: FeedStatus }) {
  return (
    <section aria-label="Rally" className="flex h-12 items-center gap-3 overflow-hidden rounded-card bg-card px-4">
      {rally ? (
        <>
          <AppLink href={`/tasks/${rally.id}`} className="font-medium whitespace-nowrap">
            {rally.id}
          </AppLink>{" "}
          <span title={rally.title} className="min-w-0 truncate">
            {rally.title}
          </span>{" "}
          <span title="Landed means merged or deployed" className="whitespace-nowrap text-text-primary/75">
            {rally.landed} of {rally.members}
            <span className="max-sm:sr-only"> {rally.members === 1 ? "task" : "tasks"}</span> landed
          </span>
        </>
      ) : (
        <span className="text-text-primary/75">No active rally</span>
      )}
      <span role="status" className="ml-auto whitespace-nowrap text-text-primary/75">
        {status === "reconnecting" ? "reconnecting…" : null}
        {status === "signed-out" ? (
          <>
            Signed out.{" "}
            <a className={linkClass} href={`/auth/login?next=${encodeURIComponent(location.pathname + location.search + location.hash)}`}>
              Sign in
            </a>
          </>
        ) : null}
      </span>
    </section>
  )
}

function Tiles({ counts }: { counts: Progress["counts"] }) {
  return (
    <dl className="grid grid-cols-2 gap-3 lg:grid-cols-4">
      {[
        [GROUPS.active.label, counts?.active],
        [GROUPS.planning.label, counts?.planning],
        [GROUPS.no_record.label, counts?.no_record],
        [GROUPS.built.label, counts?.built],
      ].map(([label, count]) => (
        <div key={label} className="flex h-20 flex-col-reverse justify-center rounded-card bg-card px-4">
          <dt className="text-text-primary/75">{label}</dt>
          <dd className="text-22 font-medium tabular-nums">{count ?? 0}</dd>
        </div>
      ))}
    </dl>
  )
}

/** Every requirement, as one bar by state, and what each state means */
function RequirementBar({ bar }: { bar: ProgressSlice[] }) {
  const count = new Map(bar.map((slice) => [slice.state, slice.count ?? 0]))
  const says = ({ state, count: n }: ProgressSlice) => `${sectionState(state).label}: ${plural(n, "requirement")}`
  return (
    <Section title="Requirements">
      {bar.length === 0 ? (
        <Empty>No spec holds a requirement.</Empty>
      ) : (
        <div role="img" aria-label={bar.map(says).join(", ")} className="flex h-3.5 gap-0.5">
          {bar.map((slice) => (
            <span
              key={slice.state}
              title={says(slice)}
              style={{ flexGrow: slice.count }}
              className={cn("min-w-1 basis-0 rounded-xs border", sectionState(slice.state).fill)}
            />
          ))}
        </div>
      )}
      <ul className="grid gap-x-8 gap-y-1.5 lg:grid-cols-2">
        {SECTION_STATES.map(({ state, label, help }) => (
          <li key={state} className="flex items-baseline gap-2">
            <span className="translate-y-0.5">
              <StateSwatch state={state} />
            </span>
            <span>
              <span className="font-medium">{label}</span> <span className="tabular-nums">{count.get(state) ?? 0}</span>{" "}
              <span className="text-text-primary/75">{help}</span>
            </span>
          </li>
        ))}
      </ul>
    </Section>
  )
}

// --- the rally being put together ---------------------------------------------

/** The draft rally with Confirm and Discard, at the bottom of the window in a space that is always there (WL-REQ-1337) */
function RallyFooter({ draft, acts }: { draft?: RallyBand; acts: ReturnType<typeof useProgressActs> }) {
  const reserved = "min-h-28 sm:min-h-14"
  if (!draft) return <div aria-hidden="true" className={reserved} />
  const offers: Record<string, { label: string; confirm: string; send: () => Promise<unknown> }> = {
    confirm: { label: "Confirm Rally", confirm: "Publish this rally", send: acts.confirm },
    discard: { label: "Discard", confirm: "Discard this rally", send: acts.discard },
  }
  return (
    <section
      aria-label="Draft rally"
      className={cn("sticky bottom-3 z-20 flex flex-wrap content-center items-center gap-x-4 gap-y-2 rounded-card bg-card px-4 shadow-md ring-1 ring-border", reserved)}
    >
      <span className="font-medium">
        Rally: {plural(draft.members, "task")} from {plural(draft.specs, "spec")}
      </span>
      {(draft.acts ?? []).map(({ act = "", reason }) => {
        const offer = offers[act]
        return offer ? (
          <TwoStepButton key={act} size="sm" variant={act === "discard" ? "outline" : "default"} confirm={offer.confirm} disabledReason={reason} onConfirm={offer.send}>
            {offer.label}
          </TwoStepButton>
        ) : null
      })}
    </section>
  )
}

const plural = (n = 0, noun: string) => `${n} ${n === 1 ? noun : `${noun}s`}`

// --- the page's own state ------------------------------------------------------

/**
 * The groups as drawn. A row changes group only while the reader is not on
 * the list: with the pointer over it, the keyboard in it, a question asked or
 * a tip pinned, it waits where it is (WL-REQ-1788). Everything else about a
 * row, and new and removed rows, shows at once.
 */
function useSettledGroups(data: Progress, list: { current: HTMLElement | null }, over: { current: boolean }) {
  // The group each row is drawn in
  const [drawn, setDrawn] = useState<Record<string, string>>({})
  const rows = (data.groups ?? []).flatMap((group) => progressRows(group).map((row) => ({ row, id: rowId(row), group: group.key ?? "" })))
  const waiting = rows.some(({ id, group }) => (drawn[id] ?? group) !== group)
  const unseen = rows.some(({ id }) => drawn[id] === undefined)

  useEffect(() => {
    const settle = () => setDrawn(Object.fromEntries((data.groups ?? []).flatMap((group) => progressRows(group).map((row) => [rowId(row), group.key ?? ""]))))
    const inUse = () => over.current || list.current?.querySelector(":focus-visible, [aria-busy], [data-pinned]") != null
    if (!waiting) {
      if (unseen) settle()
      return
    }
    if (!inUse()) return settle()
    // Asked again rather than told: a button that goes busy loses focus without an event
    const timer = setInterval(() => {
      if (!inUse()) settle()
    }, 400)
    return () => clearInterval(timer)
  }, [data, waiting, unseen, list, over])

  return (data.groups ?? [])
    .map((group) => group.key ?? "")
    .map((key) => ({ key, rows: rows.filter(({ id, group }) => (drawn[id] ?? group) === key).map(({ row }) => row) }))
    .filter((group) => group.rows.length > 0)
}

/** Which rows are open: kept for the browser tab, so a reload or a visit to a spec comes back to them */
function useOpenRows(projectId: string) {
  const key = `worklode:v1:progress-open:${projectId}`
  const [open, setOpen] = useState<ReadonlySet<string>>(() => {
    try {
      return new Set(JSON.parse(sessionStorage.getItem(key) ?? "[]") as string[])
    } catch {
      return new Set()
    }
  })
  useEffect(() => {
    try {
      sessionStorage.setItem(key, JSON.stringify([...open]))
    } catch {
      // Storage is off or full: the rows stay open until the page is left
    }
  }, [key, open])
  const toggle = useCallback((id: string) => {
    setOpen((old) => {
      const next = new Set(old)
      if (!next.delete(id)) next.add(id)
      return next
    })
  }, [])
  const show = useCallback((id: string) => setOpen((old) => (old.has(id) ? old : new Set(old).add(id))), [])
  return { open, toggle, show }
}

/** Opens a row and brings one of its plans into view, for "Go to WL-PLAN-9" and for a link that names the plan's line */
function useGoToPlan(data: Progress, open: ReadonlySet<string>, show: (id: string) => void) {
  const navigate = useNavigate()
  const hash = useLocation({ select: (location) => location.hash })
  const [linked, setLinked] = useState(hash)
  const [wanted, setWanted] = useState(hash)
  if (hash !== linked) {
    setLinked(hash)
    setWanted(hash)
  }

  useEffect(() => {
    if (!wanted) return
    const row = (data.groups ?? []).flatMap(progressRows).find((row) => row.plans?.some((plan) => planLineId(rowId(row), plan.ref ?? "") === wanted))
    // The row has to be open before the plan's line exists
    if (row && !open.has(rowId(row))) return show(rowId(row))
    const line = document.getElementById(wanted)
    setWanted("")
    line?.scrollIntoView({ block: "center" })
    line?.querySelector<HTMLElement>("a")?.focus({ preventScroll: true })
  }, [wanted, data, open, show])

  return useCallback(
    (spec: ProgressSpec, plan: string) => {
      const id = planLineId(rowId(spec), plan)
      setWanted(id)
      void navigate({ to: ".", search: true, hash: id, replace: true, hashScrollIntoView: false, resetScroll: false })
    },
    [navigate],
  )
}
