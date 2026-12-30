import { act, fireEvent } from "@testing-library/react"
import { vi } from "vitest"
import { BodyEditor, type BodyEditorInstance, type Blocks } from "@/editor/BodyEditor"
import { renderWithRouter } from "./render"

// ProseMirror measures text and BlockNote's side menu hit-tests the pointer,
// neither of which jsdom lays out. Nor has it the ClipboardEvent ProseMirror
// constructs.
export function layoutShims() {
  for (const proto of [Range.prototype, Text.prototype]) {
    Object.assign(proto, { getClientRects: () => [], getBoundingClientRect: () => new DOMRect() })
  }
  DOMRect.prototype.toJSON ??= () => ({})
  Element.prototype.getBoundingClientRect = () => new DOMRect()
  Object.assign(document, { elementFromPoint: () => null, elementsFromPoint: () => [] })
  vi.stubGlobal("ClipboardEvent", class extends Event {})
}

/** One line for each block, indented as it is nested: "bulletListItem: text" */
export function outline(blocks: readonly any[], indent = ""): string[] {
  return blocks.flatMap((b) => {
    const text = Array.isArray(b.content)
      ? runs(b.content)
      : b.content
        ? b.content.rows.map((r: any) => r.cells.map((c: any) => runs(c.content ?? c)).join(" | ")).join(" / ")
        : (b.props.markdown ?? `${b.props.url} ${b.props.caption}`)
    return [`${indent}${b.type}: ${text}`, ...outline(b.children, `${indent}  `)]
  })
}

const LETTER: Record<string, string> = { bold: "b", italic: "i", strike: "s", code: "c" }

/** Inline text with its styles in angle brackets: "a <b>bold</b>" */
const runs = (content: any[]): string =>
  content
    .map((r) => {
      if (r.type === "link") return `[${runs(r.content)}](${r.href})`
      const styles = Object.keys(r.styles).map((s) => LETTER[s] ?? s)
      return styles.map((s) => `<${s}>`).join("") + r.text + styles.toReversed().map((s) => `</${s}>`).join("")
    })
    .join("")

/** Mounts the body editor and drives it as a keyboard and a clipboard do */
export async function renderBody(blocks: Blocks, props: Partial<React.ComponentProps<typeof BodyEditor>> = {}) {
  let editor: BodyEditorInstance | null = null
  const onChange = vi.fn()
  const { unmount } = await renderWithRouter(<BodyEditor blocks={blocks} onChange={onChange} onEditor={(e) => (editor ??= e)} {...props} />)
  const view = () => editor!.prosemirrorView!

  function press(key: string, modifiers: { shiftKey?: boolean; ctrlKey?: boolean } = {}) {
    const code = { Enter: 13, Tab: 9, Backspace: 8, Delete: 46 }[key] ?? key.toUpperCase().charCodeAt(0)
    act(() => void fireEvent.keyDown(view().dom, { key, keyCode: code, ...modifiers }))
  }
  function type(text: string) {
    for (const char of text) {
      if (char === "\n") press("Enter")
      else
        act(() => {
          const v = view()
          const { from, to } = v.state.selection
          const insert = () => v.state.tr.insertText(char, from, to)
          if (!v.someProp("handleTextInput", (handle) => handle(v, from, to, char, insert))) v.dispatch(insert().scrollIntoView())
        })
    }
  }
  function paste(data: Record<string, string>, files: File[] = []) {
    const clipboardData = { types: [...Object.keys(data), ...(files.length ? ["Files"] : [])], files, items: [], getData: (t: string) => data[t] ?? "" }
    act(() => {
      fireEvent(view().dom, Object.assign(new Event("paste", { bubbles: true, cancelable: true }), { clipboardData }))
    })
  }
  return {
    editor: editor!,
    onChange,
    unmount,
    press,
    type,
    paste,
    /** Puts the cursor in the nth block that holds text, before or after its text */
    cursor(index: number, where: "start" | "end" = "end") {
      const found: number[] = []
      editor!.prosemirrorState.doc.descendants((node, pos) => {
        if (node.isTextblock) found.push(where === "start" ? pos + 1 : pos + 1 + node.content.size)
      })
      act(() => editor!._tiptapEditor.commands.setTextSelection(found.at(index)!))
    },
    outline: () => outline(editor!.document).filter((line) => line !== "paragraph: "),
  }
}
