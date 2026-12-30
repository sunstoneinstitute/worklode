import { type KeyboardEvent, useCallback, useRef } from "react"
import { SideMenuExtension, SuggestionMenu, filterSuggestionItems } from "@blocknote/core/extensions"
import {
  BasicTextStyleButton,
  BlockTypeSelect,
  CreateLinkButton,
  DragHandleMenu,
  FileCaptionButton,
  FileDeleteButton,
  FileReplaceButton,
  FormattingToolbar,
  FormattingToolbarController,
  GridSuggestionMenuController,
  NestBlockButton,
  RemoveBlockItem,
  SideMenu,
  SideMenuController,
  SuggestionMenuController,
  UnnestBlockButton,
  getDefaultReactSlashMenuItems,
  useBlockNoteEditor,
  useDictionary,
  useEditorState,
  useExtensionState,
} from "@blocknote/react"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import type { BodyEditorInstance, bodySchema } from "./BodyEditor"
import { findEmoji } from "./emoji"
import { canNest } from "./storable-extension"

// The editor's menus, with only what a Markdown body can hold (WL-REQ-1871).

type OpenRule = NonNullable<React.ComponentProps<typeof SuggestionMenuController>["shouldOpen"]>

// `/` on an empty line is a command. Anywhere else, as in "and/or" or a path,
// it is a character: the menu would take the word after it away on Enter.
const slashOpens: OpenRule = ({ selection: { $from } }) => !$from.parent.content.size && !$from.parent.type.isInGroup("tableContent")

// `:` after a word is punctuation
const emojiOpens: OpenRule = ({ selection: { $from } }) => /(?:^|[\s([])$/.test($from.parent.textBetween(0, $from.parentOffset, undefined, "\n"))

/**
 * Enter while the `/` or `:` menu is open. BlockNote takes the first item, or
 * swallows the key when there is none, and the text typed is gone. Here Enter
 * takes an item only of a `/` command that matches one or when an arrow key
 * chose it; otherwise it is Enter.
 */
export function useMenuKeys(editor: BodyEditorInstance) {
  // The query an arrow key was pressed at; BlockNote goes back to the first item when it changes
  const chosenAt = useRef<string>(undefined)
  return (event: KeyboardEvent) => {
    const menu = editor.getExtension(SuggestionMenu)
    const state = menu?.store.state
    const view = editor.prosemirrorView
    if (!menu || !state || !menu.shown() || event.nativeEvent.isComposing || !view?.dom.contains(event.target as Node)) {
      chosenAt.current = undefined
      return
    }
    if (/^(?:Arrow|Page)/.test(event.key)) chosenAt.current = state.query
    if (event.key !== "Enter" || chosenAt.current === state.query) return
    event.preventDefault()
    event.stopPropagation()
    const { $from } = editor.prosemirrorState.selection
    // Opened by the "+" button, the menu has no slash and the text is the writer's
    const command = state.triggerCharacter === "/" && $from.parent.textBetween(0, $from.parentOffset, undefined, "\n") === `/${state.query}`
    const [item] = command ? filterSuggestionItems(getDefaultReactSlashMenuItems(editor), state.query) : []
    menu.closeMenu()
    if (item) {
      menu.clearQuery()
      item.onItemClick()
    } else {
      view.someProp("handleKeyDown", (handle) => handle(view, event.nativeEvent))
    }
  }
}

function BodyFormattingToolbar() {
  const editor = useBlockNoteEditor()
  const nests = useEditorState({ editor, selector: () => canNest(editor) })
  return (
    <FormattingToolbar>
      <BlockTypeSelect />
      <FileCaptionButton />
      <FileReplaceButton />
      <FileDeleteButton />
      <BasicTextStyleButton basicTextStyle="bold" />
      <BasicTextStyleButton basicTextStyle="italic" />
      <BasicTextStyleButton basicTextStyle="strike" />
      <BasicTextStyleButton basicTextStyle="code" />
      {nests && <NestBlockButton />}
      <UnnestBlockButton />
      <CreateLinkButton />
    </FormattingToolbar>
  )
}

// A heading's `{#id}`, edited in its drag-handle menu
function AnchorField() {
  const editor = useBlockNoteEditor<
    (typeof bodySchema)["blockSchema"],
    (typeof bodySchema)["inlineContentSchema"],
    (typeof bodySchema)["styleSchema"]
  >()
  const block = useExtensionState(SideMenuExtension, { editor, selector: (s) => s?.block })
  if (block?.type !== "heading") return null
  return (
    // The menu's typeahead would swallow the keys
    <div className="bn-anchor-field" onKeyDown={(e) => e.stopPropagation()}>
      <Label htmlFor={`anchor-${block.id}`}>Anchor</Label>
      <Input
        id={`anchor-${block.id}`}
        key={block.id}
        defaultValue={block.props.anchor}
        onChange={(e) => {
          // The characters an anchor can have
          const anchor = e.target.value.replace(/[^\w.:-]/g, "-")
          if (anchor !== e.target.value) e.target.value = anchor
          editor.updateBlock(block.id, { props: { anchor } })
        }}
      />
    </div>
  )
}

function BodyDragHandleMenu({ anchors }: { anchors: boolean }) {
  const dict = useDictionary()
  return (
    <DragHandleMenu>
      <RemoveBlockItem>{dict.drag_handle.delete_menuitem}</RemoveBlockItem>
      {anchors && <AnchorField />}
    </DragHandleMenu>
  )
}

const DocumentDragHandleMenu = () => <BodyDragHandleMenu anchors />
const TaskDragHandleMenu = () => <BodyDragHandleMenu anchors={false} />

/** `anchors`: as BodyEditor's */
export function BodyMenus({ anchors }: { anchors: boolean }) {
  const editor = useBlockNoteEditor()
  const emojiItems = useCallback(
    async (query: string) =>
      findEmoji(query)
        .slice(0, 100)
        .map((glyph) => ({ id: glyph, onItemClick: () => editor.insertInlineContent(glyph) })),
    [editor],
  )
  return (
    <>
      <SideMenuController sideMenu={(props) => <SideMenu {...props} dragHandleMenu={anchors ? DocumentDragHandleMenu : TaskDragHandleMenu} />} />
      <FormattingToolbarController formattingToolbar={BodyFormattingToolbar} />
      <SuggestionMenuController triggerCharacter="/" shouldOpen={slashOpens} />
      <GridSuggestionMenuController triggerCharacter=":" columns={10} minQueryLength={2} getItems={emojiItems} shouldOpen={emojiOpens} />
    </>
  )
}
