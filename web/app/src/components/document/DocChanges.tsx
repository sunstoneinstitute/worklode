import { type ReactNode, useEffect, useRef, useState } from "react"
import { type DocTextName, useDocBlocks } from "@/api/docs"
import { useLanding } from "@/components/document/use-landing"
import { BodyChanges } from "@/components/view/BodyChanges"
import { LoadError, LoadingBlock } from "@/components/ui/load-state"
import type { Blocks } from "@/editor/BodyEditor"
import type { ComparedRule } from "@/editor/body-diff"

/**
 * What changed between two texts of a document, as one text (WL-REQ-1926).
 * `sha` is the hash of the second, when the page offers to accept it.
 * `rules` are the ones it shows, for a link to `#rule-<n>` and to edit them.
 */
export function DocChanges({ id, from, to, sha, rules }: { id: number; from: DocTextName; to: DocTextName; sha?: string; rules?: ComparedRule[] }) {
  const before = useDocBlocks(id, from)
  const after = useDocBlocks(id, to, sha)
  if (!after.data && after.isError) return <LoadError message="Couldn't load the changes." onRetry={() => void after.refetch()} />
  if (before.isPending || !after.data) return <LoadingBlock label="Loading" className="h-80" />
  return (
    <Landing>
      <BodyChanges
        key={`${before.data?.sha}:${after.data.sha}`}
        before={(before.data?.blocks as Blocks | undefined) ?? null}
        after={after.data.blocks as Blocks}
        rules={rules}
      />
    </Landing>
  )
}

/** Scrolls to the place the address names once the comparison is on screen */
function Landing({ children }: { children: ReactNode }) {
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
  useLanding(drawn)
  return <div ref={box}>{children}</div>
}
