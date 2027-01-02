import { type ComponentProps, type Dispatch, type SetStateAction, useCallback, useEffect, useMemo, useState } from "react"
import type { UseQueryResult } from "@tanstack/react-query"
import { type Review, type ReviewThread, useMe, useReviewGuide } from "@/api/queries"
import { type ReviewPull, changeRead, useOpenChangeThread, useReviewDiffs } from "@/api/changereview"
import { AppLink } from "@/components/view/app-link"
import { Main } from "@/components/view/main"
import { useDraft } from "@/hooks/use-draft"
import { useNewer } from "@/hooks/use-newer"
import { usePageTitle } from "@/hooks/use-page-title"
import { usePersonName } from "@/hooks/use-person-name"
import { type LineTarget, type Place, covers, findRow, placeThreads, pullKey, pullName, rowLine } from "./change"
import { ChangeReviewContext, type Drafts, NO_DRAFTS } from "./context"
import { DecisionBar, type Freshness } from "./DecisionBar"
import { type FileView, PAGE_ROWS, type PlacedThread } from "./FileDiff"
import { Findings } from "./Findings"
import { focusRow } from "./focus"
import { Fold, GatePanel } from "./GatePanel"
import { Guide } from "./Guide"
import { PullDiff } from "./PullDiff"
import { Unsent } from "./Unsent"
import "./review.css"

const NO_PULLS: ReviewPull[] = []
const NO_THREADS: ReviewThread[] = []

/**
 * May this change merge? The gate and its reasons, the findings, the diff of
 * each pull request, and a verdict (WL-REQ-1775, WL-REQ-1777).
 *
 * A verdict names the commits on screen. `seen` pins them: newer ones, which the
 * page asks for every 30 seconds, change nothing the reader is looking at, but
 * close the verdict until the reader loads them.
 */
export function ChangeReview({ id, review, query }: {
  id: string
  review: Review
  /** The read `review` came from */
  query: UseQueryResult<Review>
}) {
  const me = useMe().id
  const personName = usePersonName()
  const nameOf = (actor: string | undefined) => (actor === me ? "You" : personName(actor ?? ""))
  const newer = useNewer(query, changeRead(id)).change !== undefined
  const guide = useReviewGuide(id, review.rounds?.at(-1)?.focused ?? false).data
  const { values: drafts, setValues: setDrafts } = useDraft<Drafts>({ actor: me ?? "", form: "change-review", recordId: id, initial: NO_DRAFTS })
  const [said, announce] = useState("")

  const current = review.pulls ?? NO_PULLS
  const [seen, setSeen] = useState(current)
  // With nothing on screen there is nothing to hold still
  if (!seen.length && current.length) setSeen(current)
  const [conflict, setConflict] = useState(false)
  // A pull request that merged or closed leaves the change; the others are still as seen
  const moved = !covers(seen, current)
  const pulls = moved ? seen : current
  const diffs = useReviewDiffs(id, pulls)
  const ahead = pulls.some((p, i) => {
    const head = diffs.results[i].data?.head
    return head !== undefined && head !== p.head_sha
  })
  const writable = review.state !== "closed"

  const [loading, setLoading] = useState(false)
  const [failed, setFailed] = useState<Error | null>(null)
  const freshness: Freshness = {
    stale: moved || conflict || newer ? "This change has moved since you opened it." : ahead ? "GitHub has newer commits than this page knows of." : "",
    loading,
    failed,
    load: async () => {
      setLoading(true)
      setFailed(null)
      try {
        const fresh = (await query.refetch({ throwOnError: true })).data?.pulls ?? NO_PULLS
        // At the same commits only the diffs can be out of date
        if (covers(seen, fresh)) await diffs.reload()
        setSeen(fresh)
        setConflict(false)
        announce("The change was loaded again")
      } catch (e) {
        setFailed(e as Error)
      } finally {
        setLoading(false)
      }
    },
  }

  const threads = review.threads ?? NO_THREADS
  const shown = useMemo(() => pulls.map((p, i) => ({ key: pullKey(p), repo: p.repo, files: diffs.files[i] ?? [] })), [pulls, diffs.files])
  const places = useMemo(() => placeThreads(threads, shown), [threads, shown])
  const open = useMemo(() => {
    const byPull = new Map(shown.map((p) => [p.key, new Map<string, PlacedThread[]>()]))
    for (const thread of threads) {
      const place = places.get(thread.id ?? 0)
      if (!place || thread.status !== "open") continue
      const byPath = byPull.get(place.pull)!
      byPath.set(place.path, [...(byPath.get(place.path) ?? []), { thread, row: place.row }])
    }
    return byPull
  }, [threads, places, shown])

  // The line the comment form is on, found again by its text after a new version
  const target = useMemo(() => {
    const line = drafts.target
    const file = line && shown.find((p) => p.key === line.pull)?.files.find((f) => f.path === line.path)
    const row = file ? findRow(file, line) : null
    const now = file && row !== null ? rowLine(file.rows[row]) : null
    return line && row !== null && now ? { line: { ...line, ...now }, row } : null
  }, [drafts.target, shown])
  const settled = diffs.results.every((d) => !d.isPending)

  const [views, setViews] = useState<Record<string, Record<string, FileView>>>({})
  const setView = useCallback((pull: string, next: Record<string, FileView>) => setViews((v) => ({ ...v, [pull]: { ...v[pull], ...next } })), [])

  // A jump runs once the file it opened is on the page
  const [jump, setJump] = useState<{ thread: ReviewThread; place: Place } | null>(null)
  useEffect(() => {
    if (!jump) return
    const p = shown.findIndex((s) => s.key === jump.place.pull)
    const domId = `f${p}-${shown[p]?.files.findIndex((f) => f.path === jump.place.path)}`
    const { row } = jump.place
    const to = document.getElementById(row === null ? `${domId}-t${jump.thread.id}` : `${domId}-r${row}`)
    to?.scrollIntoView({ block: "center" })
    if (row === null) to?.querySelector("button")?.focus({ preventScroll: true })
    else focusRow(domId, row)
    // Lines above were laid out by estimate until now, so settle on the line once more
    const frame = requestAnimationFrame(() => to?.scrollIntoView({ block: "center" }))
    return () => cancelAnimationFrame(frame)
  }, [jump]) // eslint-disable-line react-hooks/exhaustive-deps -- `shown` is read as of the jump
  const goTo = (thread: ReviewThread, place: Place) => {
    const view = views[place.pull]?.[place.path]
    const drawn = view?.rows ?? PAGE_ROWS
    // A line past the end comes with a page after it
    const rows = place.row !== null && place.row >= drawn ? place.row + PAGE_ROWS : drawn
    setView(place.pull, { [place.path]: { ...view, open: true, rows } })
    setJump({ thread, place })
  }

  // Held here because the comment form is a new one on every line it moves to
  const opening = useOpenChangeThread(id)
  const context = { id, writable, drafts, setDrafts, opening, nameOf, announce }
  const name = review.task || (review.pr_repo ? pullName({ repo: review.pr_repo, number: review.pr_number }) : "")
  const about = review.subject_title || pulls[0]?.title
  usePageTitle([name, about].filter(Boolean).join(" "))

  return (
    <ChangeReviewContext value={context}>
      <Main className="flex min-h-[calc(100dvh-var(--header-height))] flex-col gap-5 p-5 pt-6 pb-0 lg:min-h-0 lg:flex-1 lg:p-page lg:pt-10 lg:pb-0">
        <h1 className="text-22 leading-tight font-medium [overflow-wrap:anywhere]">
          {review.task ? (
            <AppLink href={review.subject_url || `/${review.task}`}>{name}</AppLink>
          ) : (
            name
          )}{" "}
          {about}
        </h1>
        <div className="flex flex-col gap-8 pb-8 xl:flex-row">
          <div className="review-side flex flex-col gap-6">
            <GatePanel review={review} pulls={current} nameOf={nameOf} />
            {pulls.length || threads.length ? <Findings threads={threads} places={places} onJump={goTo} /> : null}
            {guide ? (
              <Fold label="The author's guide">
                <Guide guide={guide} />
              </Fold>
            ) : null}
          </div>
          <div className="flex min-w-0 flex-1 flex-col gap-8">
            {settled ? <Unsent threads={threads} placed={writable && !!target} deciding={writable && pulls.length > 0} /> : null}
            {pulls.map((pull, i) => (
              <Pull
                key={pullKey(pull)}
                index={i}
                pull={pull}
                titled={!!review.task}
                diff={diffs.results[i]}
                threads={open.get(pullKey(pull))!}
                target={target}
                views={views[pullKey(pull)]}
                setView={setView}
                setTarget={writable ? setDrafts : undefined}
              />
            ))}
          </div>
        </div>
        <p role="status" className="sr-only">
          {said}
        </p>
        {writable && (pulls.length || newer) ? (
          <DecisionBar
            review={review}
            me={me}
            pulls={pulls}
            unreadable={new Set(pulls.filter((_, i) => diffs.results[i].isError).map(pullKey))}
            waiting={!settled}
            freshness={freshness}
            onConflict={() => {
              setConflict(true)
              void query.refetch() // the page already offers to load it
            }}
          />
        ) : null}
      </Main>
    </ChangeReviewContext>
  )
}

/** Binds one pull request's callbacks once, so typing elsewhere redraws none of its lines */
function Pull({ index, pull, setView, setTarget, ...rest }: {
  index: number
  pull: ReviewPull
  setView: (pull: string, views: Record<string, FileView>) => void
  setTarget?: Dispatch<SetStateAction<Drafts>>
} & Pick<ComponentProps<typeof PullDiff>, "titled" | "diff" | "threads" | "target" | "views">) {
  const key = pullKey(pull)
  const files = rest.diff.data?.files
  const onView = useCallback((path: string, view: FileView) => setView(key, { [path]: view }), [setView, key])
  const onViews = useCallback((views: Record<string, FileView>) => setView(key, views), [setView, key])
  const onPick = useCallback(
    (path: string, row: number | null) => {
      const line = row === null ? null : rowLine(files?.find((f) => f.path === path)?.rows[row])
      const target: LineTarget | null = line && { pull: key, repo: pull.repo ?? "", path, ...line }
      setTarget?.((d) => ({ ...d, target }))
    },
    [setTarget, files, key, pull.repo],
  )
  return <PullDiff domId={`f${index}`} pull={pull} {...rest} onView={onView} onViews={onViews} onPick={setTarget && onPick} />
}
