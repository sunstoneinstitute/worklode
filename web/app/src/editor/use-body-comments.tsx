import { useMemo, useRef, useState } from "react"
import { type ThreadSubject, useMe, useThreads } from "@/api/queries"
import type { Block } from "./bytes"
import { CommentPanel } from "./CommentPanel"
import { type BodyComments, type SelectionAnchor, openRanges } from "./threads"

/**
 * A read body's threads (WL-REQ-1317): `comments` goes to its BodyView, which
 * highlights the open ones and reports a selection, and `panel` lists them and
 * starts a new one from that selection. `blocks`, `body` and `version` are the
 * ones the BodyView shows. `comparing` says the page shows the body's changes,
 * or the body with drafts in place, instead of the stored text. `sections` is the body's headings by their anchor.
 */
export function useBodyComments(
  subject: ThreadSubject,
  { blocks, body, version, comparing, sections }: { blocks: Block[]; body: string; version: number; comparing?: boolean | "drafts"; sections?: Record<string, string> },
) {
  const readOnly = !useMe().id
  const threads = useThreads(subject)
  const [pending, setPending] = useState<SelectionAnchor | null>(null)
  const { kind, id } = subject
  const box = useRef<HTMLElement>(null)
  const comments = useMemo<BodyComments>(
    () => ({
      source: blocks,
      body,
      highlights: openRanges(threads.data ?? [], { kind, id, ref: "" }, version),
      onSelect: readOnly ? undefined : setPending,
      onEnter: () => box.current?.querySelector<HTMLElement>("#thread-body")?.focus(),
    }),
    [threads.data, blocks, body, kind, id, version, readOnly],
  )
  const panel = (
    <CommentPanel
      ref={box}
      reading
      subject={subject}
      version={version}
      threads={threads.data ?? []}
      pending={pending}
      onOpened={() => setPending(null)}
      readOnly={readOnly}
      comparing={comparing}
      sections={sections}
    />
  )
  return { comments, panel }
}
