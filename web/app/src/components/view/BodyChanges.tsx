import { type ReactNode, useEffect, useRef, useState } from "react"
import { flushSync } from "react-dom"
import { useNavigate, useRouterState, useSearch } from "@tanstack/react-router"
import { cn } from "cn"
import { Button } from "@/components/ui/button"
import { LoadingBlock } from "@/components/ui/load-state"
import { linkClass } from "@/components/view/app-link"
import { BodyCanvas, BodyView, type ViewEditor, useLinkedTerms } from "@/editor/BodyView"
import type { Blocks } from "@/editor/BodyEditor"
import type { ComparedRule, SectionChange } from "@/editor/body-diff"

type Changes = { editor: ViewEditor; same: boolean; sections: SectionChange[] } | "failed"

/**
 * What turned `before` into `after`, as one read-only body: added text green
 * and underlined, removed text red and struck through (WL-REQ-1912). Load both
 * with `?as=blocks&reading=true`. A text with several headings starts with the
 * list of those whose section changed. `before` is null when the old text could
 * not be loaded: the new text then shows alone and says so. `rules` gives each
 * rule's heading its place in the page and a link to edit it. Reads its props
 * once: remount it (a new key) to compare other versions.
 */
export function BodyChanges({ before, after, rules }: { before: Blocks | null; after: Blocks; rules?: ComparedRule[] }) {
  const linkedBefore = useLinkedTerms(before ?? NONE)
  const linkedAfter = useLinkedTerms(after)
  const [changes, setChanges] = useState<Changes | undefined>(before ? undefined : "failed")
  const [only, setOnly] = useState(false)
  // A link to a section that is hidden shows the whole text again
  const hash = useRouterState({ select: (state) => state.location.hash })
  const seen = useRef(hash)
  useEffect(() => {
    if (hash === seen.current) return
    seen.current = hash
    const target = document.getElementById(hash)
    if (!target?.closest(".bn-unchanged")) return
    requestAnimationFrame(() => {
      flushSync(() => setOnly(false))
      target.scrollIntoView()
    })
  }, [hash])
  useEffect(() => {
    if (changes) return
    let live = true
    // The comparison is a chunk of its own, and runs once that has loaded
    import("@/editor/body-diff")
      .then(({ createChangesEditor }) => {
        if (live) setChanges(createChangesEditor(linkedBefore, linkedAfter, rules))
      })
      .catch((error: unknown) => {
        console.error("comparing two versions failed", error)
        if (live) setChanges("failed")
      })
    return () => {
      live = false
    }
  }, [changes, linkedBefore, linkedAfter, rules])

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
      {changes.same ? <p role="status">The text did not change.</p> : changes.sections.filter((section) => section.id).length > 1 ? <ChangedSections sections={changes.sections} only={only} onOnly={setOnly} /> : null}
      <div id={TOP}>
        <BodyCanvas editor={changes.editor} className={cn("bn-changes", only && "bn-only-changed")} />
      </div>
    </div>
  )
}

/** The id of the compared text, for a link to what stands above its first heading */
const TOP = "changes-start"
/** Links shown before the reader asks for the rest */
const FEW = 8

const plural = (n: number, noun: string) => `${n} ${noun}${n === 1 ? "" : "s"}`

/** Where the changes are: how many sections, a link to each, and the way to show them alone */
function ChangedSections({ sections, only, onOnly }: { sections: SectionChange[]; only: boolean; onOnly: (only: boolean) => void }) {
  const [all, setAll] = useState(false)
  const parts = sections.filter((section) => section.id)
  const changed = sections.filter(({ change }) => change && change !== "number")
  const inParts = changed.filter((section) => section.id).length
  const renumbered = sections.filter(({ change }) => change === "number").length
  const start = changed.length > inParts
  return (
    <div className="flex flex-col items-start gap-2 rounded-card bg-surface p-4">
      <p role="status">
        {inParts || !start ? (
          <>
            <strong className="font-medium">
              {inParts || "None"} of {plural(parts.length, "section")} changed
            </strong>
            {start ? ", and the text above them" : null}.
          </>
        ) : (
          <strong className="font-medium">Only the text above the sections changed.</strong>
        )}
        {renumbered ? ` ${plural(renumbered, inParts || start ? "other section" : "section")} only got a new number.` : null}
      </p>
      {changed.length > 0 ? (
        <ul aria-label="Changed sections" className="flex flex-col gap-1.5">
          {(all ? changed : changed.slice(0, FEW)).map(({ id, heading, change }) => (
            <li key={id}>
              {/* The browser's own jump: it works again after the reader scrolled away, and moves the keyboard along */}
              <a href={`#${id || TOP}`} className={cn(linkClass, "wrap-anywhere")}>
                {id ? heading : "Above the first section"}
              </a>
              {change === "changed" ? null : <span className="text-text-primary/75"> ({change})</span>}
            </li>
          ))}
        </ul>
      ) : null}
      <div className="flex flex-wrap gap-2 empty:hidden">
        {changed.length > FEW && !all ? (
          <Button type="button" size="sm" variant="outline" onClick={() => setAll(true)}>
            List all {changed.length}
          </Button>
        ) : null}
        {changed.length > 0 && changed.length < sections.length ? (
          <Button type="button" size="sm" variant="outline" onClick={() => onOnly(!only)}>
            {only ? "Show the whole text" : "Show only the changed sections"}
          </Button>
        ) : null}
      </div>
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
