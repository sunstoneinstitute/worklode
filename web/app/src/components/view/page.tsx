import type { ReactNode } from "react"
import type { UseQueryResult } from "@tanstack/react-query"
import { cn } from "cn"
import { HttpError } from "@/api/queries"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import { KeepWritten } from "@/components/view/keep-written"
import { Main } from "@/components/view/main"
import { usePageTitle } from "@/hooks/use-page-title"
import { NotFound } from "@/pages/NotFound"

/** A page's one `<main>`: the shared margins, its `<h1>` and the tab title */
export function Page({
  title,
  tabTitle,
  chips,
  actions,
  meta,
  children,
}: {
  title: ReactNode
  /** The browser tab's name, when `title` is not plain text */
  tabTitle?: string
  /** Status and identity chips, on the title's line */
  chips?: ReactNode
  /** The page's buttons, right of the title */
  actions?: ReactNode
  /** The line of facts under the title */
  meta?: ReactNode
  children: ReactNode
}) {
  usePageTitle(tabTitle ?? (typeof title === "string" ? title : undefined))
  return (
    <Main className="flex w-full min-w-0 flex-col gap-8 p-5 pt-8 text-sm text-text-primary lg:p-page">
      <header className="flex flex-col gap-3">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2">
            <h1 className="min-w-0 text-22 leading-tight font-medium wrap-anywhere">{title}</h1>
            {chips}
          </div>
          {actions ? <div className="flex flex-wrap items-center gap-2.5">{actions}</div> : null}
        </div>
        {meta ? <div className="flex flex-wrap items-center gap-x-5 gap-y-1.5 text-text-primary/75">{meta}</div> : null}
      </header>
      <KeepWritten>{children}</KeepWritten>
    </Main>
  )
}

/** A titled part of a page. `count` shows beside the title. */
export function Section({
  title,
  count,
  id,
  actions,
  className,
  children,
}: {
  title: string
  count?: number
  id?: string
  actions?: ReactNode
  className?: string
  children: ReactNode
}) {
  return (
    <section aria-label={title} id={id} className={cn("flex min-w-0 flex-col gap-3", className)}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="min-w-0 text-lg font-medium wrap-anywhere">
          {title}
          {count === undefined ? null : <span className="ml-2 text-sm font-normal text-text-primary/60">{count}</span>}
        </h2>
        {actions}
      </div>
      {children}
    </section>
  )
}

/** A part of a page that starts closed: a native `<details>`, so it works from the keyboard and with find-in-page */
export function Disclosure({
  title,
  count,
  id,
  open,
  onToggle,
  children,
}: {
  title: string
  count?: ReactNode
  id?: string
  open?: boolean
  /** Told when it opens and closes, for a part that reads its data only while open */
  onToggle?: (open: boolean) => void
  children: ReactNode
}) {
  return (
    <details id={id} open={open} onToggle={onToggle && ((event) => onToggle(event.currentTarget.open))} className="group/disclosure min-w-0 border-t border-divider-line/40 py-3 last:border-b">
      <summary className="flex cursor-pointer list-none items-center gap-2 text-lg font-medium outline-none focus-visible:ring-3 focus-visible:ring-ring/80 [&::-webkit-details-marker]:hidden">
        <span aria-hidden="true" className="text-sm transition-transform group-open/disclosure:rotate-90">
          ›
        </span>
        <h2>{title}</h2>
        {count === undefined ? null : <span className="text-sm font-normal text-text-primary/60">{count}</span>}
      </summary>
      <div className="flex min-w-0 flex-col gap-3 pt-3">{children}</div>
    </details>
  )
}

/** The one-line answer of a list with nothing in it. Never an empty container. */
export function Empty({ children }: { children: ReactNode }) {
  return <p className="text-text-primary/75">{children}</p>
}

/** A named fact: "Owner stig". Renders nothing when the value is empty. */
export function Fact({ label, children }: { label: string; children: ReactNode }) {
  if (children === undefined || children === null || children === "") return null
  return (
    <span>
      <span className="text-text-primary/60">{label}</span> <span className="text-text-primary">{children}</span>
    </span>
  )
}

/**
 * A page that hangs on one query: loading, not found, failed with Retry, or
 * the data. `noun` completes "Couldn't load <noun>."
 */
export function QueryPage<T>({ query, noun, children }: { query: UseQueryResult<T>; noun: string; children: (data: T) => ReactNode }) {
  if (query.data !== undefined) return children(query.data)
  if (query.error instanceof HttpError && query.error.status === 404) return <NotFound />
  return (
    <Main className="p-5 pt-8 lg:p-page">
      {query.isError ? (
        <LoadError message={`Couldn't load ${noun}.`} onRetry={() => void query.refetch()} />
      ) : (
        <LoadingBlock label={`Loading ${noun}`} className="h-64" />
      )}
    </Main>
  )
}

/** A section that hangs on one query, inside a page that already rendered */
export function QueryPart<T>({ query, noun, children }: { query: UseQueryResult<T>; noun: string; children: (data: T) => ReactNode }) {
  if (query.data !== undefined) return children(query.data)
  if (query.isError) return <LoadError message={`Couldn't load ${noun}.`} onRetry={() => void query.refetch()} />
  return <LoadingBlock label={`Loading ${noun}`} className="h-24" />
}
