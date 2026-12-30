import { type ReactNode, useEffect, useRef, useState } from "react"
import { useRouterState } from "@tanstack/react-router"
import { useDocBlocks } from "@/api/docs"
import { useLanding } from "@/components/document/use-landing"
import { BodyChanges } from "@/components/view/BodyChanges"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import type { Blocks } from "@/editor/BodyEditor"

/**
 * What changed between two texts of a document, as one text (WL-REQ-1926).
 * `ruleAnchors` says at which section a rule stands, for a link to `#rule-<n>`:
 * the compared text carries the sections' anchors only.
 */
export function DocChanges({ id, from, to, ruleAnchors }: { id: number; from: number; to: number | "candidate"; ruleAnchors?: Record<string, string> }) {
  const before = useDocBlocks(id, from)
  const after = useDocBlocks(id, to)
  if (after.isError) return <LoadError message="Couldn't load the changes." onRetry={() => void after.refetch()} />
  if (before.isPending || after.isPending) return <LoadingBlock label="Loading" className="h-80" />
  return (
    <Landing ruleAnchors={ruleAnchors}>
      <BodyChanges
        key={`${before.data?.sha}:${after.data.sha}`}
        before={(before.data?.blocks as Blocks | undefined) ?? null}
        after={after.data.blocks as Blocks}
      />
    </Landing>
  )
}

/** Scrolls to the place the address names once the comparison is on screen */
function Landing({ ruleAnchors, children }: { ruleAnchors?: Record<string, string>; children: ReactNode }) {
  const box = useRef<HTMLDivElement>(null)
  const [drawn, setDrawn] = useState(false)
  useEffect(() => {
    if (drawn || !box.current) return
    const look = () => {
      if (box.current?.querySelector(".bn-block")) setDrawn(true)
    }
    const watch = new MutationObserver(look)
    watch.observe(box.current, { childList: true, subtree: true })
    look()
    return () => watch.disconnect()
  }, [drawn])
  const hash = useRouterState({ select: (state) => state.location.hash })
  useLanding(drawn, ruleAnchors?.[hash])
  return <div ref={box}>{children}</div>
}
