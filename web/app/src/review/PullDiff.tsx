import { type UseQueryResult } from "@tanstack/react-query"
import { HttpError } from "@/api/queries"
import type { PullDiffData, ReviewPull } from "@/api/changereview"
import { Button } from "@/components/ui/button"
import { LoadingBlock } from "@/components/ui/load-state"
import { cn } from "cn"
import { type LineTarget, collapsedReason, pullKey, pullName, shortSha } from "./change"
import { useChangeReview } from "./context"
import { Counts, FileDiff, type FileView, type PlacedThread } from "./FileDiff"
import { link, outlineButton, quietButton } from "./styles"

const NONE: PlacedThread[] = []

/** One pull request of the change: its files, or why they cannot be shown */
export function PullDiff({ domId, pull, titled, diff, threads, target, views, onView, onViews, onPick }: {
  domId: string
  pull: ReviewPull
  /** Off when the page's own heading is this pull request's title */
  titled: boolean
  diff: UseQueryResult<PullDiffData>
  /** By file path */
  threads: Map<string, PlacedThread[]>
  target: { line: LineTarget; row: number } | null
  /** By file path */
  views: Record<string, FileView> | undefined
  onView: (path: string, view: FileView) => void
  onViews: (views: Record<string, FileView>) => void
  onPick?: (path: string, row: number | null) => void
}) {
  const { nameOf } = useChangeReview()
  const files = diff.data?.files ?? []
  const anyOpen = files.some((f) => views?.[f.path]?.open ?? !collapsedReason(f))
  return (
    <section aria-label={`Changes in ${pullName(pull)}`} className="flex flex-col gap-3">
      <header className="flex items-end gap-3">
        <div className="min-w-0 flex-1">
          <h2 className="text-lg leading-snug font-medium [overflow-wrap:anywhere]">
            {pullName(pull)} {titled ? <span className="font-normal">{pull.title}</span> : null}
          </h2>
          <p className="text-sm text-muted-foreground [overflow-wrap:anywhere]">
            {pull.author ? `By ${nameOf(pull.author)}. ` : ""}Commit <span className="font-mono text-xs">{shortSha(pull.head_sha)}</span> into {pull.base_ref}
            {diff.data ? (
              <>
                {". "}
                {files.length === 1 ? "1 file" : `${files.length} files`},{" "}
                <Counts additions={files.reduce((n, f) => n + f.additions, 0)} deletions={files.reduce((n, f) => n + f.deletions, 0)} />
              </>
            ) : null}
          </p>
        </div>
        {files.length > 1 ? (
          <Button variant="ghost" className={cn(quietButton, "-mr-3 lg:mr-0")} onClick={() => onViews(Object.fromEntries(files.map((f) => [f.path, { ...views?.[f.path], open: !anyOpen }])))}>
            {anyOpen ? "Fold all" : "Open all"}
          </Button>
        ) : null}
      </header>
      {diff.isPending ? (
        <LoadingBlock label={`Loading the changes in ${pullName(pull)}`} className="h-64" />
      ) : diff.isError ? (
        <Unreadable pull={pull} error={diff.error} onRetry={() => void diff.refetch()} busy={diff.isFetching} />
      ) : files.length === 0 ? (
        <p className="rounded-lg border bg-surface p-4 text-sm">This pull request changes no files.</p>
      ) : (
        <div className="-mx-5 flex flex-col gap-3 lg:mx-0">
          {files.map((file, i) => (
            <FileDiff
              key={file.path}
              domId={`${domId}-${i}`}
              file={file}
              view={views?.[file.path]}
              threads={threads.get(file.path) ?? NONE}
              target={target?.line.pull === pullKey(pull) && target.line.path === file.path ? target : null}
              onView={onView}
              onPick={onPick}
            />
          ))}
        </div>
      )}
    </section>
  )
}

function Unreadable({ pull, error, onRetry, busy }: { pull: ReviewPull; error: Error; onRetry: () => void; busy: boolean }) {
  const status = error instanceof HttpError ? error.status : 0
  const large = status === 413 || /too large|too_large|exceeded the maximum/i.test(error.message)
  return (
    <div role="alert" className="flex flex-col gap-3 rounded-lg border bg-surface p-4 text-sm">
      <p className="font-medium">{large ? "This diff is too large to show here." : status >= 500 ? "GitHub could not be read, so this diff is not shown." : "This diff cannot be shown."}</p>
      <p className="text-muted-foreground [overflow-wrap:anywhere]">The server said: {error.message}</p>
      <p>
        The rest of this page works. Read commit <span className="font-mono text-xs">{shortSha(pull.head_sha)}</span> on{" "}
        <a href={`${pull.url}/files`} target="_blank" rel="noreferrer" className={link}>
          GitHub
        </a>{" "}
        before you decide.
      </p>
      {large ? null : (
        <Button variant="outline" className={cn(outlineButton, "self-start")} disabled={busy} onClick={onRetry}>
          Try again
        </Button>
      )}
    </div>
  )
}
