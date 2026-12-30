import { act, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { beforeAll, beforeEach, expect, test, vi } from "vitest"
import { renderWithRouter } from "@/test/render"
import { ONE_STOP } from "./BodyKeys"
import { BodyView } from "./BodyView"
import type { Blocks } from "./BodyEditor"

// jsdom lays nothing out and has no Selection.modify: here every text is one line
beforeAll(() => {
  for (const proto of [Range.prototype, Text.prototype]) {
    Object.assign(proto, { getClientRects: () => [new DOMRect()], getBoundingClientRect: () => new DOMRect() })
  }
  Object.assign(document, { elementFromPoint: () => null, elementsFromPoint: () => [] })
  Element.prototype.scrollIntoView ??= () => {}
})
beforeEach(() => {
  Selection.prototype.modify = function (alter?: string, direction?: string, by?: string) {
    const forward = direction === "forward" || direction === "right"
    const node = this.focusNode!
    const to = by === "line" ? -1 : by === "lineboundary" ? (forward ? node.textContent!.length : 0) : this.focusOffset + (forward ? 1 : -1)
    const place: [Node, number] = to < 0 || to > node.textContent!.length ? [document.body, 0] : [node, to]
    if (alter === "extend") this.extend(...place)
    else this.collapse(...place)
  }
})

const text = (value: string) => [{ type: "paragraph", content: [{ type: "text", text: value, offset: 0 }], range: { start: 0, end: value.length } }] as unknown as Blocks
const where = () => [document.activeElement?.getAttribute("aria-label"), getSelection()?.focusOffset]
const press = (keys: string) => userEvent.keyboard(keys)
// 20 ms after it gets the focus, ProseMirror puts the selection back where it last read it: faster than a person types, not than a test
const settle = () => act(() => new Promise((done) => setTimeout(done, 30)))

async function show(...labels: string[]) {
  const onSelect = vi.fn()
  const onEnter = vi.fn()
  await renderWithRouter(
    <>
      <div {...{ [ONE_STOP]: "" }}>
        {labels.map((label) => (
          <BodyView key={label} label={label} blocks={text(`Text ${label}`)} comments={{ source: text(`Text ${label}`) as never, body: `Text ${label}`, highlights: [], onSelect, onEnter }} />
        ))}
        <BodyView label="Quiet" blocks={text("No comments here")} />
      </div>
      <button type="button">After</button>
    </>,
  )
  await screen.findByLabelText(labels[0])
  return { onSelect, onEnter }
}

test("the bodies of one text are one Tab stop, the last one visited", async () => {
  await show("One", "Two", "Three")
  const stops = () => ["One", "Two", "Three", "Quiet"].map((label) => screen.getByLabelText(label).tabIndex)
  expect(stops()).toEqual([0, -1, -1, -1])
  await userEvent.tab()
  expect(where()).toEqual(["One", 0])
  await press("{ArrowDown}")
  expect(where()).toEqual(["Two", 0])
  expect(stops()).toEqual([-1, 0, -1, -1])
  await userEvent.tab()
  expect(screen.getByRole("button", { name: "After" })).toHaveFocus()
  await userEvent.tab({ shift: true })
  expect(where()[0]).toBe("Two")
  // Back up, the caret arrives behind the last letter
  await press("{ArrowUp}")
  expect(where()).toEqual(["One", 8])
  await press("{ArrowRight}")
  expect(where()).toEqual(["Two", 0])
  await press("{Control>}{ArrowDown}{/Control}")
  expect(where()).toEqual(["Three", 0])
})

test("beyond the first and the last text the arrow keys are the page's", async () => {
  await show("One", "Two")
  await userEvent.tab()
  const taken = () => {
    const event = new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true })
    act(() => void document.activeElement!.dispatchEvent(event))
    return event.defaultPrevented
  }
  expect(taken()).toBe(false)
  expect(where()).toEqual(["One", 0])
  await press("{ArrowDown}")
  expect(taken()).toBe(true)
})

test("Shift selects within the body, and Enter goes on to the comment", async () => {
  const { onSelect, onEnter } = await show("One", "Two")
  await userEvent.tab()
  await settle()
  await press("{Enter}")
  expect(onEnter).not.toHaveBeenCalled()
  await press("{ArrowRight}{Shift>}{ArrowRight}{ArrowRight}{ArrowRight}{/Shift}")
  expect(getSelection()?.toString()).toBe("ext")
  await waitFor(() => expect(onSelect).toHaveBeenLastCalledWith({ start: 1, end: 4, quote: "ext" }))
  await press("{Shift>}{ArrowDown}{/Shift}")
  expect(getSelection()?.toString()).toBe("ext One")
  await press("{Enter}")
  expect(onEnter).toHaveBeenCalledOnce()
})
