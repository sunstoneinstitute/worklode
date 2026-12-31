import { useEffect, useRef, useState } from "react"
import type { ViewEditor } from "./BodyView"

/** On an element whose bodies share one Tab stop, for a text drawn as several of them */
export const ONE_STOP = "data-one-tab-stop"

type Move = [direction: "backward" | "forward" | "left" | "right", by: "line" | "character" | "word" | "lineboundary"]
const MOVES: Record<string, Move> = {
  ArrowUp: ["backward", "line"],
  ArrowDown: ["forward", "line"],
  ArrowLeft: ["left", "character"],
  ArrowRight: ["right", "character"],
  Home: ["backward", "lineboundary"],
  End: ["forward", "lineboundary"],
}

const COMMENTABLE = '.bn-editor[data-commentable="true"]'
/** The bodies `root` shares its Tab stop with, itself among them */
const group = (root: HTMLElement) => [...(root.closest(`[${ONE_STOP}]`)?.querySelectorAll<HTMLElement>(COMMENTABLE) ?? [root])]

/** The place before the first letter of `root` a reader sees, or behind the last one */
function edge(root: HTMLElement, end: boolean): [Node, number] {
  const seen = (text: Node) => (text.parentElement?.checkVisibility?.() === false ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT)
  const texts = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, seen)
  const text = (end ? texts.lastChild() : texts.firstChild()) ?? root
  return [text, end && text !== root ? (text.textContent?.length ?? 0) : 0]
}

/**
 * Lets the keyboard read, select and comment in a body nobody can edit, where a
 * browser draws no caret and moves none (WL-REQ-335). The arrow keys, Home and
 * End move a caret and select with Shift; Enter on a selection calls `onEnter`.
 * Bodies inside a ONE_STOP element share one Tab stop, the one last visited, and
 * the caret goes from each to the next. With Ctrl or Alt it goes by words, and
 * up or down to the next body at once.
 */
export function BodyKeys({ editor, onEnter }: { editor: ViewEditor; onEnter?: () => void }) {
  const [caret, setCaret] = useState<{ left: number; top: number; height: number }>()
  const mark = useRef<HTMLSpanElement>(null)
  const enter = useRef(onEnter)
  useEffect(() => {
    enter.current = onEnter
  }, [onEnter])

  useEffect(() => {
    const wire = () => {
      const root = editor.domElement!
      const draw = () => {
        const selection = getSelection()
        if (document.activeElement !== root || !root.matches(":focus-visible") || !root.contains(selection?.focusNode ?? null)) return setCaret(undefined)
        const at = document.createRange()
        at.setStart(selection!.focusNode!, selection!.focusOffset)
        const rect = at.getClientRects()[0]
        const box = root.getBoundingClientRect()
        setCaret(rect && { left: rect.left - box.left, top: rect.top - box.top, height: rect.height })
      }
      const onFocus = () => {
        for (const body of group(root)) body.tabIndex = body === root ? 0 : -1
        // A click has put the selection where it wants it
        if (root.matches(":focus-visible") && !root.contains(getSelection()?.focusNode ?? null)) getSelection()?.collapse(...edge(root, false))
        draw()
      }
      const onKey = (event: KeyboardEvent) => {
        const selection = getSelection()
        // A link or a button inside the text keeps its own keys
        if (event.target !== root || !selection || event.metaKey) return
        if (event.key === "Enter" && enter.current && !selection.isCollapsed && root.contains(selection.focusNode)) {
          event.preventDefault()
          enter.current()
        }
        const move = MOVES[event.key]
        const far = event.ctrlKey || event.altKey
        if (!move || (far && move[1] === "lineboundary")) return
        if (!root.contains(selection.focusNode)) selection.collapse(...edge(root, false))
        const place = () => [selection.anchorNode, selection.anchorOffset, selection.focusNode, selection.focusOffset] as const
        const from = place()
        if (!far || move[1] === "character") {
          selection.modify(event.shiftKey ? "extend" : "move", move[0], far ? "word" : move[1])
          const stuck = place().every((part, i) => part === from[i])
          if (root.contains(selection.focusNode) && !stuck) return event.preventDefault()
        }
        // The text ends here, or the reader leaves it
        const back = move[0] === "backward" || move[0] === "left"
        const [anchor, offset, focus, focusOffset] = from
        if (event.shiftKey) {
          // A comment is on one stretch of the text, so a selection ends with it
          selection.setBaseAndExtent(anchor!, offset, ...edge(root, !back))
          return event.preventDefault()
        }
        selection.setBaseAndExtent(anchor!, offset, focus!, focusOffset)
        const bodies = group(root)
        const next = bodies[bodies.indexOf(root) + (back ? -1 : 1)]
        if (move[1] !== "lineboundary") {
          // Beyond the first and the last text the key scrolls the page as ever
          if (!next) return
          next.focus({ preventScroll: true })
          selection.collapse(...edge(next, back && !far))
        }
        event.preventDefault()
      }
      root.dataset.commentable = "true"
      if (group(root).some((body) => body !== root && body.tabIndex === 0)) root.tabIndex = -1
      root.addEventListener("focus", onFocus)
      root.addEventListener("blur", draw)
      root.addEventListener("keydown", onKey)
      document.addEventListener("selectionchange", draw)
      addEventListener("resize", draw)
      return () => {
        root.removeEventListener("focus", onFocus)
        root.removeEventListener("blur", draw)
        root.removeEventListener("keydown", onKey)
        document.removeEventListener("selectionchange", draw)
        removeEventListener("resize", draw)
      }
    }
    if (editor.domElement) return wire()
    let unwire = () => {}
    const stop = editor.onMount(() => {
      unwire = wire()
    })
    return () => {
      stop()
      unwire()
    }
  }, [editor])

  useEffect(() => {
    mark.current?.scrollIntoView({ block: "nearest", inline: "nearest" })
  }, [caret?.left, caret?.top])
  return caret ? <span ref={mark} aria-hidden="true" className="bn-caret" style={caret} /> : null
}
