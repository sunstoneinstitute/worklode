import { useMemo } from "react"
import { useParams } from "@tanstack/react-router"
import { BlockNoteView } from "@blocknote/shadcn"
import "@blocknote/shadcn/style.css"
import { useHtmlDark } from "@/hooks/use-dark-mode"
import { type Blocks, useBodyEditor } from "./BodyEditor"
import { linkTerms } from "./term-marks"
import { type BodyComments, useThreadMarks } from "./threads"

/**
 * A document body, read-only. Reads `blocks` once: remount it (a new key) to
 * show other blocks. Under a project's route, term marks show as links to the
 * project's term pages (WL-REQ-1640).
 */
export function BodyView({ blocks, comments }: { blocks: Blocks; comments?: BodyComments }) {
  const isDark = useHtmlDark()
  const { projectId } = useParams({ strict: false })
  const editor = useBodyEditor(projectId ? (linkTerms(blocks as never, projectId) as Blocks) : blocks, true)
  // Thread ranges map through the runs shown, so the source is linked too
  const shown = useMemo(
    () => (comments && projectId ? { ...comments, source: linkTerms(comments.source, projectId) } : comments),
    [comments, projectId],
  )
  const onSelectionChange = useThreadMarks(editor, shown)
  return (
    <BlockNoteView
      className="bn-view"
      editor={editor}
      editable={false}
      theme={isDark ? "dark" : "light"}
      onSelectionChange={onSelectionChange}
    />
  )
}
