import { type MouseEvent, useEffect, useMemo } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { useParams, useRouter } from "@tanstack/react-router"
import { useCreateBlockNote } from "@blocknote/react"
import { BlockNoteView } from "@blocknote/shadcn"
import "@blocknote/shadcn/style.css"
import { useHtmlDark } from "@/hooks/use-dark-mode"
import { appPath, isPlainClick } from "@/lib/ref-path"
import type { Blocks } from "./BodyEditor"
import { drawDiagrams } from "./diagrams"
import { linkTerms } from "./term-marks"
import { type BodyComments, threadHighlights, useThreadMarks } from "./threads"
import { viewSchema } from "./view-schema"

/** An editor that shows blocks and takes no edits. It reads `blocks` once, when made. */
export function useViewEditor(blocks: Blocks) {
  return useCreateBlockNote({
    schema: viewSchema,
    initialContent: blocks.length ? (blocks as never) : undefined,
    trailingBlock: false,
    // A link on a page opens in place, unlike one being edited
    links: { HTMLAttributes: { target: null, rel: "nofollow" } },
    domAttributes: { editor: { "aria-label": "Body", role: "document" } },
    extensions: [() => ({ key: "threadHighlights", prosemirrorPlugins: [threadHighlights] })],
  })
}

/** Follows a link in a body inside the app when the app draws its target */
export function useBodyLinks() {
  const router = useRouter()
  const queryClient = useQueryClient()
  return (event: MouseEvent) => {
    const href = (event.target as Element).closest?.("a[href]")?.getAttribute("href")
    if (!href || !isPlainClick(event)) return
    const path = appPath(href, queryClient)
    if (!path) return
    event.preventDefault()
    router.history.push(path)
  }
}

/**
 * A document body, read-only. Reads `blocks` once: remount it (a new key) to
 * show other blocks. Load them with `?as=blocks&reading=true`, which links
 * references and renders what the editor has no block for. Under a project's
 * route, term marks show as links to the project's term pages (WL-REQ-1640).
 * `anchors` writes each heading's anchor beside it, for comparing an edit.
 */
export function BodyView({ blocks, comments, anchors = false }: { blocks: Blocks; comments?: BodyComments; anchors?: boolean }) {
  const isDark = useHtmlDark()
  const router = useRouter()
  const { projectId } = useParams({ strict: false })
  const editor = useViewEditor(projectId ? (linkTerms(blocks as never, projectId) as Blocks) : blocks)
  // Thread ranges map through the runs shown, so the source is linked too
  const shown = useMemo(
    () => (comments && projectId ? { ...comments, source: linkTerms(comments.source, projectId) } : comments),
    [comments, projectId],
  )
  const onSelectionChange = useThreadMarks(editor, shown)
  const onClick = useBodyLinks()
  useEffect(() => {
    let clear = () => {}
    const mounted = () => {
      const root = editor.domElement
      if (root) clear = drawDiagrams(root)
    }
    const stop = editor.domElement ? mounted() : editor.onMount(mounted)
    return () => {
      stop?.()
      clear()
    }
    // The drawings carry the theme's colours
  }, [editor, isDark])
  useEffect(() => {
    // The body arrives after the page, so the router's own jump found nothing
    const jump = () => {
      const id = router.state.location.hash
      if (id) [...(editor.domElement?.querySelectorAll("[id]") ?? [])].find((el) => el.id === id)?.scrollIntoView()
    }
    if (!editor.domElement) return editor.onMount(jump)
    jump()
  }, [editor, router])
  return (
    <BlockNoteView
      className={anchors ? "bn-view bn-anchors" : "bn-view"}
      editor={editor}
      editable={false}
      theme={isDark ? "dark" : "light"}
      formattingToolbar={false}
      linkToolbar={false}
      slashMenu={false}
      sideMenu={false}
      filePanel={false}
      tableHandles={false}
      emojiPicker={false}
      onSelectionChange={onSelectionChange}
      onClick={onClick}
    />
  )
}
