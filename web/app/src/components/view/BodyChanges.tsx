import { type ReactNode, useEffect, useState } from "react"
import { useNavigate, useSearch } from "@tanstack/react-router"
import { cn } from "cn"
import { LoadingBlock } from "@/components/ui/load-state"
import { BodyCanvas, BodyView, type ViewEditor, useLinkedTerms } from "@/editor/BodyView"
import type { Blocks } from "@/editor/BodyEditor"

type Changes = { editor: ViewEditor; same: boolean } | "failed"

/**
 * What turned `before` into `after`, as one read-only body: added text green
 * and underlined, removed text red and struck through (WL-REQ-1912). Load both
 * with `?as=blocks&reading=true`. `before` is null when the old text could not
 * be loaded: the new text then shows alone and says so. Reads its props once:
 * remount it (a new key) to compare other versions.
 */
export function BodyChanges({ before, after }: { before: Blocks | null; after: Blocks }) {
  const linkedBefore = useLinkedTerms(before ?? NONE)
  const linkedAfter = useLinkedTerms(after)
  const [changes, setChanges] = useState<Changes | undefined>(before ? undefined : "failed")
  useEffect(() => {
    if (changes) return
    let live = true
    // The comparison is a chunk of its own, and runs once that has loaded
    import("@/editor/body-diff")
      .then(({ createChangesEditor }) => {
        if (live) setChanges(createChangesEditor(linkedBefore, linkedAfter))
      })
      .catch((error: unknown) => {
        console.error("comparing two versions failed", error)
        if (live) setChanges("failed")
      })
    return () => {
      live = false
    }
  }, [changes, linkedBefore, linkedAfter])

  if (!changes) return <LoadingBlock label="Comparing the versions" className="h-40" />
  if (changes === "failed")
    return (
      <div className="flex flex-col gap-4">
        <p role="status">The changes could not be shown. This is the new text.</p>
        <BodyView blocks={after} />
      </div>
    )
  return (
    <div className="flex flex-col gap-4">
      {changes.same ? <p role="status">The text did not change.</p> : null}
      <BodyCanvas editor={changes.editor} className="bn-changes" />
    </div>
  )
}

const NONE: Blocks = []

/** A heading or title that may have changed: the old one struck through beside the new one, as plain text */
export function TextChange({ before, after }: { before?: string; after?: string }) {
  if (before === undefined || before === after) return <>{after}</>
  return (
    <>
      <del className="bn-deleted">{before}</del> <ins className="bn-inserted">{after}</ins>
    </>
  )
}

/**
 * Switches a page's body between what changed since the accepted version and
 * the newer text alone, which is `?view=draft` in the address. `newer` names
 * that text: a draft, or the candidate text of an accepted document.
 */
export function ChangesSwitch({ from, to, newer = "Draft" }: { from: number; to: number; newer?: "Draft" | "Candidate" }) {
  const { view } = useSearch({ strict: false }) as { view?: unknown }
  const plain = view === "draft"
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
      <div role="group" aria-label="Show" className="inline-flex rounded-full bg-muted p-0.5">
        <Choice view={undefined} active={!plain}>
          Changes
        </Choice>
        <Choice view="draft" active={plain}>
          {newer}
        </Choice>
      </div>
      <span className="text-text-primary/75">
        {newer} v{to} against accepted v{from}
      </span>
    </div>
  )
}

function Choice({ view, active, children }: { view?: string; active: boolean; children: ReactNode }) {
  const navigate = useNavigate()
  return (
    <button
      type="button"
      aria-pressed={active}
      onClick={() => void navigate({ to: ".", search: ((old: Record<string, unknown>) => ({ ...old, view })) as never, resetScroll: false })}
      className={cn(
        "cursor-pointer rounded-full px-3 py-1 font-medium outline-none focus-visible:ring-3 focus-visible:ring-ring/50",
        active ? "bg-card text-text-primary shadow-sm" : "text-text-primary/75 hover:text-text-primary",
      )}
    >
      {children}
    </button>
  )
}
