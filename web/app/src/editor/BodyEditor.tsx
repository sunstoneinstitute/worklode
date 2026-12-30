import { useEffect, useRef } from "react"
import { type BlockNoteEditorOptions, BlockNoteSchema, markdownToHTML } from "@blocknote/core"
import { FilePanelExtension } from "@blocknote/core/extensions"
import { createReactBlockSpec, useCreateBlockNote } from "@blocknote/react"
import { BlockNoteView } from "@blocknote/shadcn"
import "@blocknote/shadcn/style.css"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { useHtmlDark } from "@/hooks/use-dark-mode"
import { BodyMenus, useMenuKeys } from "./menus"
import { blockSpecs, keyboard, styleSpecs } from "./schema"
import { bodyRules } from "./storable-extension"
import { type BodyComments, threadHighlights, useThreadMarks } from "./threads"

const { heading, source, callout, image } = blockSpecs

// schema.ts's block set, with React renderers for its three custom specs
export const bodySchema = BlockNoteSchema.create({
  blockSpecs: {
    ...blockSpecs,
    heading: createReactBlockSpec(heading.config, {
      parse: heading.implementation.parse,
      experimental_keyboard: keyboard.heading,
      render: ({ block, contentRef }) => {
        const Tag = `h${block.props.level}` as "h1"
        return (
          <div className="bn-heading">
            <Tag ref={contentRef} />
            {block.props.anchor ? (
              <span className="bn-anchor" contentEditable={false}>
                #{block.props.anchor}
              </span>
            ) : null}
          </div>
        )
      },
    })(),
    source: createReactBlockSpec(source.config, {
      render: ({ block, editor }) => (
        <textarea
          aria-label="Markdown source"
          className="bn-source"
          spellCheck={false}
          readOnly={!editor.isEditable}
          value={block.props.markdown}
          onChange={(e) => editor.updateBlock(block, { props: { markdown: e.target.value } })}
        />
      ),
    })(),
    image: createReactBlockSpec(image.config, {
      parse: image.implementation.parse,
      toExternalHTML: ({ block }) => <img src={block.props.url} alt={block.props.caption} />,
      render: ({ block, editor }) =>
        block.props.url ? (
          <figure className="bn-image">
            <img src={block.props.url} alt={block.props.caption} draggable={false} />
            {block.props.caption && <figcaption>{block.props.caption}</figcaption>}
          </figure>
        ) : (
          <EditorButton variant="outline" onClick={() => editor.getExtension(FilePanelExtension)?.showMenu(block.id)}>
            Add image
          </EditorButton>
        ),
    })(),
    callout: createReactBlockSpec(callout.config, {
      experimental_keyboard: keyboard.callout,
      render: ({ block, contentRef }) => (
        <div className="bn-callout">
          <Badge variant="secondary" contentEditable={false}>
            {block.props.kind}
          </Badge>
          <div ref={contentRef} />
        </div>
      ),
    })(),
  },
  styleSpecs,
})

export type Blocks = (typeof bodySchema.PartialBlock)[]

/**
 * Our Button for BlockNote's menus, but not a submit button unless asked.
 * BlockNote leaves `type` off some buttons (Add block, Nest, Unnest), and an
 * edit page puts the editor inside a form, where such a button submits it.
 */
export function EditorButton(props: React.ComponentProps<typeof Button>) {
  return <Button type="button" {...props} />
}

// BlockNote renders these in place of its own. Only components without
// portals may be passed (BlockNote's shadcn guide); our Card is the blue
// quick-link card, not a neutral surface, so it is left out.
const SHADCN_COMPONENTS = {
  Badge: { Badge },
  Button: { Button: EditorButton },
  Input: { Input },
  Label: { Label },
  Tabs: { Tabs, TabsContent, TabsList, TabsTrigger },
}

// A `<` that opens a tag, comment or declaration, not `<https://…>`,
// `<a@b.c>` or a link's `(<destination>)`
const TAG_OPEN = /(?<!\]\()<(?=[a-z/!?])(?![a-z][a-z0-9+.-]+:|[^\s<>@]+@[^\s<>]+>)/gi
// A private-use character, which no Markdown rule reads
const LT = "\uE000"

/** BlockNote's Markdown to HTML, with raw tags kept as text */
const markdownToSafeHTML = (md: string) => markdownToHTML(md.replace(TAG_OPEN, LT)).replaceAll(LT, "&lt;")

// BlockNote pastes text by way of HTML and leaves its tags raw, so a pasted
// `<ref>` vanishes and a `<title>` takes the rest of the text with it.
const pasteHandler: NonNullable<BlockNoteEditorOptions<any, any, any>["pasteHandler"]> = ({ event, editor, defaultPasteHandler }) => {
  const vscode = event.clipboardData?.getData("vscode-editor-data")
  const mode = vscode && JSON.parse(vscode).mode
  if (mode && editor.getTextCursorPosition().block.type !== "codeBlock") {
    const code = document.createElement("code")
    code.className = `language-${mode}`
    code.textContent = event.clipboardData!.getData("text/plain").replace(/\r\n?/g, "\n")
    editor.pasteHTML(`<pre>${code.outerHTML}</pre>`, true)
    return true
  }
  // The default handler decides what is Markdown, then calls this
  editor.pasteMarkdown = (md) => editor.pasteHTML(markdownToSafeHTML(md))
  return defaultPasteHandler()
}

// Any address may be a link, also one BlockNote does not know the scheme of,
// but not one that runs a script
const isValidLink = (href: string) => !/^[^a-z]*(?:javascript|vbscript|data):/i.test(href)

// One editor for editing and reading. It reads `blocks` once, when made:
// to show other blocks, remount it (a new key). `anchors`: as BodyEditor's.
export function useBodyEditor(blocks: Blocks, anchors: boolean) {
  return useCreateBlockNote({
    schema: bodySchema,
    pasteHandler,
    // Slots for what Markdown can't store (see schema.ts)
    disableExtensions: ["blockTextColor", "blockBackgroundColor", "textAlignment"],
    links: { isValidLink },
    // A paste is already converted. These rules read its text as Markdown again,
    // in code too: `__init__` would become a bold `init`.
    _tiptapOptions: { enablePasteRules: false },
    initialContent: blocks.length ? blocks : undefined,
    domAttributes: { editor: { "aria-label": "Body" } },
    extensions: [() => ({ key: "threadHighlights", prosemirrorPlugins: [threadHighlights] }), bodyRules({ anchors })],
  })
}

export type BodyEditorInstance = ReturnType<typeof useBodyEditor>

interface BodyEditorProps {
  blocks: Blocks
  onChange: (blocks: (typeof bodySchema.Block)[]) => void
  readOnly?: boolean
  /** Receives the mounted editor, and null when it goes, for a toolbar outside it. Keep it stable. */
  onEditor?: (editor: BodyEditorInstance | null) => void
  /** Thread highlights and the selection a thread starts from; none on a task body (WL-REQ-1317) */
  comments?: BodyComments
  /** Whether a heading can have an anchor, `## Title {#id}`: in a document or rule body, not in a task's */
  anchors?: boolean
}

/** A document body in BlockNote. Reports blocks on edits that change them, never on open. */
export function BodyEditor({ blocks, onChange, readOnly = false, onEditor, comments, anchors = false }: BodyEditorProps) {
  const isDark = useHtmlDark()
  const editor = useBodyEditor(blocks, anchors)
  const onKeyDownCapture = useMenuKeys(editor)
  useEffect(() => {
    onEditor?.(editor)
    return () => onEditor?.(null)
  }, [editor, onEditor])
  const onSelectionChange = useThreadMarks(editor, comments)
  // BlockNote reports transactions that leave the document as it was
  const last = useRef<string>(undefined)
  useEffect(() => {
    last.current = JSON.stringify(editor.document)
  }, [editor])
  const report = () => {
    const json = JSON.stringify(editor.document)
    if (json === last.current) return
    last.current = json
    onChange(editor.document)
  }
  return (
    <BlockNoteView
      className="bn-field flex min-h-80 flex-col rounded-lg border border-border p-4 focus-within:border-ring"
      editor={editor}
      editable={!readOnly}
      theme={isDark ? "dark" : "light"}
      sideMenu={false}
      slashMenu={false}
      emojiPicker={false}
      formattingToolbar={false}
      shadCNComponents={SHADCN_COMPONENTS as never}
      onChange={report}
      onSelectionChange={onSelectionChange}
      onKeyDownCapture={onKeyDownCapture}
    >
      <BodyMenus anchors={anchors} />
    </BlockNoteView>
  )
}
