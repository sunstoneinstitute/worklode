import { type CSSProperties, type KeyboardEvent, type MouseEvent, type ReactNode, memo, useState } from "react"
import { cn } from "cn"
import { focusIsLost } from "@/lib/focus"
import type { ReviewThread } from "@/api/queries"
import { ChevronRightIcon } from "@/components/icons"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { type LineTarget, collapsedReason, commentRow, rowLine } from "./change"
import { Composer, type ComposerFocus } from "./Composer"
import type { DiffFile, DiffRow } from "./diff"
import { lineCount } from "./diff"
import { focusRow } from "./focus"
import { quietButton } from "./styles"
import { ThreadCard } from "./ThreadCard"

/** Rows drawn before "Show more", and rows per chunk the browser may skip laying out */
export const PAGE_ROWS = 2000
const CHUNK_ROWS = 50

/** An open thread and its row, or null when its line is not in the diff */
export type PlacedThread = { thread: ReviewThread; row: number | null }
/** A person's choices on a file: open or not, and how many rows of it to draw */
export type FileView = { open?: boolean; rows?: number }

const number = new Intl.NumberFormat("en")
const STATUS: Record<string, string> = { added: "New", deleted: "Deleted", renamed: "Renamed", copied: "Copied" }

/**
 * One file of a diff: a header that sticks and folds, then its lines. A tap on
 * a line opens the comment form under it; its open threads show there too.
 */
export const FileDiff = memo(function FileDiff({ domId, file, view, threads, target, onView, onPick }: {
  /** Prefix of the file's element ids */
  domId: string
  file: DiffFile
  view?: FileView
  threads: PlacedThread[]
  /** The comment form's line, when it is in this file */
  target: { line: LineTarget; row: number } | null
  onView: (path: string, view: FileView) => void
  /** Undefined on a closed review */
  onPick?: (path: string, row: number | null) => void
}) {
  const reason = collapsedReason(file)
  const open = view?.open ?? (target !== null || !reason)
  const slash = file.path.lastIndexOf("/") + 1
  const renamed = file.oldPath && file.oldPath !== file.path ? `from ${file.oldPath}` : ""
  const mode = file.oldMode && file.newMode && file.oldMode !== file.newMode ? `mode ${file.oldMode} to ${file.newMode}` : ""
  const folded = !open && reason ? `${reason}, ${number.format(lineCount(file))} lines` : ""
  const about = [file.path.slice(0, slash).replace(/\/$/, ""), renamed, mode, folded].filter(Boolean)
  const count = threads.length

  return (
    <div id={domId} className="diff-file border-y bg-surface lg:rounded-lg lg:border-x">
      <h3 className="diff-file-header z-20 border-b bg-surface text-sm lg:rounded-t-lg">
        <button
          type="button"
          aria-expanded={open}
          className="flex min-h-12 w-full cursor-pointer items-center gap-2 bg-muted px-3 py-1.5 text-left lg:rounded-t-lg"
          onClick={(e) => {
            // Folding from the middle of a file would leave the reader far below it
            const box = e.currentTarget.closest<HTMLElement>(".diff-file")
            const stuck = open && box && box.getBoundingClientRect().top < e.currentTarget.getBoundingClientRect().top
            onView(file.path, { ...view, open: !open })
            if (stuck) requestAnimationFrame(() => box.scrollIntoView({ block: "start" }))
          }}
        >
          <ChevronRightIcon size={20} className={cn("shrink-0 transition-transform", open && "rotate-90")} />
          <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
            <span className="font-medium">{file.path.slice(slash)}</span>
            {about.map((line) => (
              <span key={line} className="block text-xs font-normal text-muted-foreground">
                {line}
              </span>
            ))}
          </span>
          <span className="flex shrink-0 flex-col items-end gap-0.5 text-xs font-normal tabular-nums">
            <span className="flex items-center gap-1.5">
              {STATUS[file.status] ? <Badge variant="outline">{STATUS[file.status]}</Badge> : null}
              {file.binary ? "Binary" : <Counts additions={file.additions} deletions={file.deletions} />}
            </span>
            {count ? <span className="text-muted-foreground">{count === 1 ? "1 comment" : `${count} comments`}</span> : null}
          </span>
        </button>
      </h3>
      {open ? <FileBody domId={domId} file={file} rows={view?.rows ?? PAGE_ROWS} view={view} threads={threads} target={target} onView={onView} onPick={onPick} /> : null}
    </div>
  )
})

export function Counts({ additions, deletions }: { additions: number; deletions: number }) {
  return (
    <span className="whitespace-nowrap">
      <span aria-hidden="true">
        +{number.format(additions)} &minus;{number.format(deletions)}
      </span>
      <span className="sr-only">
        {number.format(additions)} added, {number.format(deletions)} deleted
      </span>
    </span>
  )
}

function FileBody({ domId, file, rows, view, threads, target, onView, onPick }: {
  domId: string
  file: DiffFile
  rows: number
  view?: FileView
  threads: PlacedThread[]
  target: { line: LineTarget; row: number } | null
  onView: (path: string, view: FileView) => void
  onPick?: (path: string, row: number | null) => void
}) {
  const last = Math.min(file.rows.length, Math.max(rows, (target?.row ?? 0) + 1))
  const digits = String(file.rows.reduce((max, r) => Math.max(max, "new" in r ? r.new : 0, "old" in r ? r.old : 0), 0)).length
  const adrift = threads.filter((t) => t.row === null)
  // What the comment form focuses: it mounts anew at each line. Null for one restored from a draft.
  const [focus, setFocus] = useState<ComposerFocus>(null)

  // One handler for every line: a tap anywhere on it, or Enter on its button
  const pick = (e: MouseEvent) => {
    const row = (e.target as Element).closest<HTMLElement>(".diff-row")
    if (!row || !onPick) return
    // A drag that selected text to copy is no tap; Enter comes with detail 0
    if (e.detail > 0 && window.getSelection()?.isCollapsed === false) return
    const at = commentRow(file.rows, Number(row.dataset.row))
    if (at === null) return
    setFocus("text")
    onPick(file.path, at)
  }
  const move = (e: KeyboardEvent) => {
    const step = e.key === "ArrowDown" ? 1 : e.key === "ArrowUp" ? -1 : 0
    const from = (e.target as Element).closest<HTMLElement>(".diff-gutter")?.closest<HTMLElement>(".diff-row")
    if (!step || !from) return
    const at = commentRow(file.rows, Number(from.dataset.row), step)
    if (at === null || at >= last) return
    e.preventDefault()
    focusRow(domId, at)
  }

  const inserts = new Map<number, ReactNode>()
  for (const { thread, row } of threads) {
    if (row === null) continue
    inserts.set(
      row,
      <>
        {inserts.get(row)}
        <div key={thread.id} id={`${domId}-t${thread.id}`} className="diff-insert">
          <ThreadCard thread={thread} located onResolved={() => focusRow(domId, row)} />
        </div>
      </>,
    )
  }
  if (target && onPick) {
    const step = (way: "up" | "down") => {
      const at = commentRow(file.rows, target.row, way === "up" ? -1 : 1)
      if (at === null || at >= last) return null
      return () => {
        setFocus(way)
        onPick(file.path, at)
      }
    }
    inserts.set(
      target.row,
      <>
        {inserts.get(target.row)}
        <div key="composer" className="diff-insert">
          <Composer
            target={target.line}
            blob={file.status === "deleted" ? file.oldBlob : file.newBlob}
            onMove={{ up: step("up"), down: step("down") }}
            focus={focus}
            onClose={() => {
              onPick(file.path, null)
              // Not when the reader went on to another field while the comment was sent
              requestAnimationFrame(() => focusIsLost() && focusRow(domId, target.row))
            }}
          />
        </div>
      </>,
    )
  }

  const chunks: ReactNode[] = []
  const first = commentRow(file.rows, 0)
  for (let from = 0; from < last; from += CHUNK_ROWS) {
    const to = Math.min(from + CHUNK_ROWS, last)
    const mine = [...inserts].filter(([row]) => row >= from && row < to)
    chunks.push(
      <Chunk
        key={from}
        domId={domId}
        rows={file.rows}
        from={from}
        to={to}
        first={first}
        commentable={!!onPick}
        picked={target && target.row >= from && target.row < to ? target.row : null}
        // Most chunks hold no thread: null keeps their memo while a comment opens elsewhere
        inserts={mine.length ? new Map(mine) : null}
      />,
    )
  }

  return (
    // The lines are the controls; these handlers only catch what bubbles from them
    <div className="diff-body" style={{ "--digits": digits } as CSSProperties} onClick={pick} onKeyDown={move}>
      {adrift.map(({ thread }) => (
        <div key={thread.id} id={`${domId}-t${thread.id}`} className="diff-insert">
          <ThreadCard thread={thread} onResolved={() => document.getElementById(domId)?.querySelector("button")?.focus()} />
        </div>
      ))}
      {file.rows.length === 0 ? <p className="p-3 font-sans text-sm">{emptyReason(file)}</p> : chunks}
      {last < file.rows.length ? (
        <Button variant="ghost" className={cn(quietButton, "w-full rounded-none font-sans")} onClick={() => onView(file.path, { ...view, open: true, rows: last + PAGE_ROWS })}>
          Show more, {number.format(file.rows.length - last)} lines left
        </Button>
      ) : null}
    </div>
  )
}

function emptyReason(file: DiffFile): string {
  if (file.binary) return "A binary file. Read it on GitHub."
  if (file.oldMode && file.newMode && file.oldMode !== file.newMode) return "Only the file mode changed."
  if (file.status === "renamed" || file.status === "copied") return "Moved with no change to its lines."
  return "An empty file."
}

const Chunk = memo(function Chunk({ domId, rows, from, to, first, commentable, picked, inserts }: {
  domId: string
  rows: DiffRow[]
  from: number
  to: number
  /** The file's one tab stop; the arrow keys go on from there */
  first: number | null
  commentable: boolean
  picked: number | null
  inserts: Map<number, ReactNode> | null
}) {
  const out: ReactNode[] = []
  for (let i = from; i < to; i++) {
    out.push(<Row key={i} id={`${domId}-r${i}`} index={i} row={rows[i]} tabStop={i === first} commentable={commentable} picked={i === picked} />)
    if (inserts?.has(i)) out.push(<div key={`i${i}`}>{inserts.get(i)}</div>)
  }
  return (
    <div className="diff-chunk" style={{ "--rows": to - from } as CSSProperties}>
      {out}
    </div>
  )
})

const SIDE = { addition: "added line", deletion: "deleted line", context: "line" }

function Row({ id, index, row, tabStop, commentable, picked }: { id: string; index: number; row: DiffRow; tabStop: boolean; commentable: boolean; picked: boolean }) {
  if (row.kind === "hunk") return <div className="diff-hunk">{`Line ${row.new || row.old}${row.text ? `: ${row.text}` : ""}`}</div>
  if (row.kind === "remark") return <div className="diff-remark">{row.text}</div>
  const at = commentable ? rowLine(row) : null
  const numbers = { "data-old": "old" in row ? row.old : "", "data-new": "new" in row ? row.new : "" }
  return (
    <div id={id} className="diff-row" data-row={index} data-kind={row.kind} data-picked={picked ? "" : undefined}>
      {at ? (
        <button type="button" className="diff-gutter" tabIndex={tabStop ? 0 : -1} aria-label={`Comment on ${SIDE[row.kind]} ${at.line}`} {...numbers} />
      ) : (
        <span className="diff-gutter" {...numbers} />
      )}
      <code className="diff-code">{row.text}</code>
    </div>
  )
}
