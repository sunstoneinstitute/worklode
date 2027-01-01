import { type FocusEvent, type KeyboardEvent, type PointerEvent, type ReactNode, useEffect, useRef, useState } from "react"
import { cn } from "cn"
import { Popover, PopoverAnchor, PopoverContent } from "@/components/ui/popover"
import { ClosedByReader } from "@/hooks/use-refusal"

export interface Cell {
  key: string
  /** The whole fact in words: the cell's name, and its hover text */
  label: string
  /** The state's colour */
  className: string
  /** How often a live update has changed it; a new number pulses it once */
  touch?: number
  /** What clicking the cell offers under the text: links, the merge button */
  detail?: ReactNode
}

const HOVER_MS = 150

/**
 * A row of small coloured cells, one per requirement or task (WL-REQ-1782).
 * Hovering or reaching a cell from the keyboard shows its text, which never
 * takes the pointer; clicking it pins the text open with its `detail`.
 * The strip is one tab stop, and the arrow keys move along it.
 */
export function CellStrip({ label, cells }: { label: string; cells: Cell[] }) {
  const box = useRef<HTMLSpanElement>(null)
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  const [stop, setStop] = useState<string>()
  const [tip, setTip] = useState<{ key: string; anchor: HTMLElement; pinned: boolean }>()
  useEffect(() => () => clearTimeout(timer.current), [])

  const shown = tip && cells.find((cell) => cell.key === tip.key)
  const tabStop = cells.some((cell) => cell.key === stop) ? stop : cells[0]?.key

  const unpin = () => {
    clearTimeout(timer.current)
    setTip((old) => (old?.pinned ? old : undefined))
  }

  function onPointerEnter(event: PointerEvent<HTMLElement>, key: string) {
    if (event.pointerType === "touch") return
    const anchor = event.currentTarget
    clearTimeout(timer.current)
    timer.current = setTimeout(() => setTip((old) => (old?.pinned ? old : { key, anchor, pinned: false })), HOVER_MS)
  }

  function onFocus(event: FocusEvent<HTMLElement>, key: string) {
    const anchor = event.currentTarget
    setStop(key)
    if (anchor.matches(":focus-visible")) setTip((old) => (old?.pinned ? old : { key, anchor, pinned: false }))
  }

  function onKeyDown(event: KeyboardEvent<HTMLElement>, index: number) {
    const to = { ArrowRight: index + 1, ArrowLeft: index - 1, Home: 0, End: cells.length - 1 }[event.key]
    if (to === undefined) return
    event.preventDefault()
    box.current?.querySelectorAll<HTMLElement>("[data-cell]")[to]?.focus()
  }

  return (
    <span ref={box} role="group" aria-label={label} className="flex min-w-0 flex-wrap gap-0.5">
      {cells.map((cell, index) => (
        <button
          key={cell.key}
          type="button"
          data-cell=""
          data-pinned={tip?.pinned && tip.key === cell.key ? "" : undefined}
          aria-label={cell.label}
          aria-haspopup={cell.detail ? "dialog" : undefined}
          tabIndex={cell.key === tabStop ? 0 : -1}
          className={cn(
            "relative size-3.5 shrink-0 cursor-pointer rounded-xs border outline-none focus-visible:ring-2 focus-visible:ring-ring max-sm:size-5 dark:focus-visible:ring-highlight",
            cell.className,
          )}
          onPointerEnter={(event) => onPointerEnter(event, cell.key)}
          onPointerLeave={unpin}
          onFocus={(event) => onFocus(event, cell.key)}
          onBlur={unpin}
          onKeyDown={(event) => onKeyDown(event, index)}
          onClick={(event) => {
            clearTimeout(timer.current)
            const anchor = event.currentTarget
            setTip((old) => (old?.pinned && old.key === cell.key ? undefined : { key: cell.key, anchor, pinned: true }))
          }}
        >
          {cell.touch ? (
            <span
              key={cell.touch}
              aria-hidden="true"
              className="pointer-events-none absolute -inset-0.5 animate-pulse-once rounded-sm ring-2 ring-primary motion-reduce:animate-flash-still dark:ring-highlight"
            />
          ) : null}
        </button>
      ))}
      {tip && shown ? (
        <Tip key={`${tip.key} ${tip.pinned}`} anchor={tip.anchor} pinned={tip.pinned} cell={shown} strip={box} onClose={() => setTip(undefined)} />
      ) : null}
    </span>
  )
}

function Tip({
  anchor,
  pinned,
  cell,
  strip,
  onClose,
}: {
  anchor: HTMLElement
  pinned: boolean
  cell: Cell
  strip: { current: HTMLElement | null }
  onClose: () => void
}) {
  const content = useRef<HTMLDivElement>(null)
  const escaped = useRef(false)
  const closed = useRef(false)
  return (
    <Popover
      open
      onOpenChange={(open) => {
        if (open) return
        closed.current = true
        onClose()
      }}
    >
      <PopoverAnchor virtualRef={{ current: anchor }} />
      <PopoverContent
        ref={content}
        side="top"
        collisionPadding={8}
        role={pinned ? "dialog" : "tooltip"}
        aria-label={pinned ? cell.label : undefined}
        className={cn("w-auto max-w-80 wrap-anywhere", !pinned && "pointer-events-none")}
        onOpenAutoFocus={(event) => {
          if (!pinned) event.preventDefault()
        }}
        onEscapeKeyDown={(event) => {
          // The first Escape takes back a question the merge button has asked
          if (content.current?.querySelector("[role=group]")) event.preventDefault()
          else escaped.current = true
        }}
        onInteractOutside={(event) => {
          // Its own cells answer for themselves, and a write in flight keeps its button
          if (strip.current?.contains(event.target as Node) || content.current?.querySelector("[aria-busy=true]")) event.preventDefault()
        }}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          if (escaped.current && pinned) anchor.focus()
        }}
      >
        <p>{cell.label}</p>
        {pinned ? <ClosedByReader value={closed}>{cell.detail}</ClosedByReader> : null}
      </PopoverContent>
    </Popover>
  )
}
