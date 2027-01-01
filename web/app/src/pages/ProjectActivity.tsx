import { useEffect, useState } from "react"
import { useNavigate, useParams, useSearch } from "@tanstack/react-router"
import { useProjectActivity } from "@/api/projectactivity"
import type { components } from "@/api/schema"
import { Button } from "@/components/ui/button"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import { AppLink } from "@/components/view/app-link"
import { FilterSelect } from "@/components/view/filters"
import { Empty, Page, Section } from "@/components/view/page"
import { Time } from "@/components/view/time"

type Entry = components["schemas"]["ProjectActivityEntry"]

// One request looks through a bounded stretch of the whole log, so a quiet
// project's page can come back short. The page asks on by itself until it has
// ENOUGH entries, for at most STRETCH requests, then leaves it to the reader.
const ENOUGH = 20
const STRETCH = 10

/** A project's Activity: what happened, newest first, by day */
export function ProjectActivity() {
  const { projectId } = useParams({ from: "/projects/$projectId/activity" })
  const { kind }: { kind?: string } = useSearch({ from: "/projects/$projectId/activity" })
  const navigate = useNavigate()
  const activity = useProjectActivity(projectId, kind || undefined)
  // Another project or filter starts its own count of requests
  const list = `${projectId} ${kind ?? ""}`
  const [asked, setAsked] = useState({ list, entries: ENOUGH, pages: STRETCH })
  const want = asked.list === list ? asked : { entries: ENOUGH, pages: STRETCH }
  const { data, hasNextPage, isFetching, isError, isPlaceholderData, fetchNextPage } = activity

  const entries = data?.pages.flatMap((page) => page.entries ?? []) ?? []
  const pages = data?.pages.length ?? 0
  const short = hasNextPage && !isPlaceholderData && entries.length < want.entries && pages < want.pages
  useEffect(() => {
    if (short && !isFetching && !isError) void fetchNextPage()
    // A fast answer can land before `isFetching` was ever rendered true, so the page count re-runs this too
  }, [short, isFetching, isError, pages, fetchNextPage])

  function showEarlier() {
    setAsked({ list, entries: entries.length + 1, pages: pages + STRETCH })
    void fetchNextPage()
  }

  return (
    <Page title="Activity" meta="What happened in this project, newest first. Times are UTC.">
      <div className="flex min-w-0 flex-col gap-6">
        <div>
          <FilterSelect
            label="Kind of activity"
            all="All activity"
            options={(data?.pages[0]?.kinds ?? []).map(({ value = "", label = "" }) => ({ value, label }))}
            value={kind}
            onChange={(value) =>
              void navigate({ to: ".", search: { kind: value } as never, replace: true, resetScroll: false })
            }
          />
        </div>
        {data ? (
          <>
            {byDay(entries).map(([day, list]) => (
              <Section key={day} title={dayTitle(day)}>
                <ol className="flex min-w-0 flex-col divide-y divide-divider-line/40 border-y border-divider-line/40">
                  {list.map((entry) => (
                    <ActivityRow key={entry.id} entry={entry} />
                  ))}
                </ol>
              </Section>
            ))}
            {entries.length > 0 || hasNextPage ? null : (
              <Empty>{kind ? "No activity of this kind." : "Nothing has happened in this project yet."}</Empty>
            )}
            {isError ? (
              <LoadError message="Couldn't load earlier activity." onRetry={() => void fetchNextPage()} />
            ) : hasNextPage ? (
              <div className="flex flex-wrap items-center gap-3">
                <Button variant="outline" disabled={isFetching || short} onClick={showEarlier}>
                  Show earlier
                </Button>
                <p role="status" className="text-text-primary/75">
                  {isFetching || short ? "Looking further back…" : entries.length === 0 ? "Nothing lately. There may be older activity." : ""}
                </p>
              </div>
            ) : null}
          </>
        ) : isError ? (
          <LoadError message="Couldn't load the activity." onRetry={() => void activity.refetch()} />
        ) : (
          <LoadingBlock label="Loading the activity" className="h-64" />
        )}
      </div>
    </Page>
  )
}

function ActivityRow({ entry }: { entry: Entry }) {
  return (
    <li className="flex min-w-0 gap-4 py-2.5">
      <span className="w-9 shrink-0 text-text-primary/60 tabular-nums">
        <Time value={entry.at} clock />
      </span>
      <div className="flex min-w-0 flex-col gap-1">
        <p className="wrap-anywhere">
          {(entry.sentence ?? []).map((part, i) =>
            part.url ? (
              <AppLink key={i} href={part.url}>
                {part.text}
              </AppLink>
            ) : (
              part.text
            ),
          )}
        </p>
        {entry.changes?.length ? <p className="wrap-anywhere text-text-primary/75">{entry.changes.join(" · ")}</p> : null}
        {entry.note ? <p className="wrap-anywhere whitespace-pre-line text-text-primary/75">“{entry.note}”</p> : null}
      </div>
    </li>
  )
}

/** The entries under their UTC day, both in the order they came */
function byDay(entries: Entry[]) {
  const days = new Map<string, Entry[]>()
  for (const entry of entries) {
    const day = new Date(entry.at ?? "").toISOString().slice(0, 10)
    days.set(day, [...(days.get(day) ?? []), entry])
  }
  return [...days]
}

function dayTitle(day: string, now = Date.now()) {
  const utcDay = (ms: number) => new Date(ms).toISOString().slice(0, 10)
  if (day === utcDay(now)) return "Today"
  if (day === utcDay(now - 86_400_000)) return "Yesterday"
  return new Date(day).toLocaleDateString("en-GB", { weekday: "long", day: "numeric", month: "long", year: "numeric", timeZone: "UTC" })
}
