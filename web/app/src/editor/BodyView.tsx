import { type MouseEvent, useEffect, useMemo } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { useParams, useRouter } from "@tanstack/react-router"
import type { BlockNoteEditor } from "@blocknote/core"
import { useCreateBlockNote } from "@blocknote/react"
import { BlockNoteView } from "@blocknote/shadcn"
import "@blocknote/shadcn/style.css"
import { cn } from "cn"
import { useHtmlDark } from "@/hooks/use-dark-mode"
import { appPath, isPlainClick } from "@/lib/ref-path"
import type { Blocks } from "./BodyEditor"
import { BodyKeys } from "./BodyKeys"
import { codeColours } from "./code-colours"
import { drawDiagrams } from "./diagrams"
import { watchScrollBoxes } from "./scroll-boxes"
import { linkTerms } from "./term-marks"
import { type BodyComments, threadHighlights, useThreadMarks } from "./threads"
import { type viewSchema, viewOptions } from "./view-schema"

/** Follows a link in a body inside the app when the app draws its target */
function useBodyLinks() {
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
 * `label` names it, where a page shows more than one.
 */
export function BodyView({ blocks, comments, anchors = false, label = "Body" }: { blocks: Blocks; comments?: BodyComments; anchors?: boolean; label?: string }) {
  const { projectId } = useParams({ strict: false })
  const linked = useLinkedTerms(blocks)
  const editor = useCreateBlockNote({
    ...viewOptions,
    initialContent: linked.length ? (linked as never) : undefined,
    // A stop for Tab only where text can be selected for a comment (BodyKeys)
    domAttributes: { editor: { ...viewOptions.domAttributes.editor, "aria-label": label, ...(comments?.onSelect ? { tabindex: "0" } : {}) } },
    extensions: [() => ({ key: "threadHighlights", prosemirrorPlugins: [threadHighlights, codeColours(linked)] })],
  })
  // Thread ranges map through the runs shown, so the source is linked too
  const shown = useMemo(
    () => (comments && projectId ? { ...comments, source: linkTerms(comments.source, projectId) } : comments),
    [comments, projectId],
  )
  const onSelectionChange = useThreadMarks(editor, shown)
  const canvas = <BodyCanvas editor={editor} className={anchors ? "bn-anchors" : undefined} onSelectionChange={onSelectionChange} />
  if (!comments?.onSelect) return canvas
  return (
    <div className="relative min-w-0">
      {canvas}
      <BodyKeys editor={editor as unknown as ViewEditor} onEnter={comments.onEnter} />
    </div>
  )
}

/** Blocks with their term marks as links to the project's term pages, under a project's route */
export function useLinkedTerms(blocks: Blocks): Blocks {
  const { projectId } = useParams({ strict: false })
  return useMemo(() => (projectId ? (linkTerms(blocks as never, projectId) as Blocks) : blocks), [blocks, projectId])
}

export type ViewEditor = BlockNoteEditor<typeof viewSchema.blockSchema, typeof viewSchema.inlineContentSchema, typeof viewSchema.styleSchema>

/** A read-only editor on the page, with its diagrams drawn and its links followed in the app */
export function BodyCanvas({ editor, className, onSelectionChange }: { editor: ViewEditor; className?: string; onSelectionChange?: () => void }) {
  const isDark = useHtmlDark()
  const router = useRouter()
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
    let clear = () => {}
    const mounted = () => {
      if (editor.domElement) clear = watchScrollBoxes(editor.domElement)
    }
    const stop = editor.domElement ? mounted() : editor.onMount(mounted)
    return () => {
      stop?.()
      clear()
    }
  }, [editor])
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
      className={cn("bn-view", className)}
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
