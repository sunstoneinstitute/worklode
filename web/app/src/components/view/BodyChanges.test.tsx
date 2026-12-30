import { act, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"
import type { Blocks } from "@/editor/BodyEditor"
import { renderWithRouter } from "@/test/render"
import { BodyChanges } from "./BodyChanges"

const p = (text: string) => ({ type: "paragraph", content: [{ type: "text", text, styles: {} }] })
const blocks = (...list: unknown[]) => list as Blocks

afterEach(() => vi.restoreAllMocks())

test("shows what changed in one body that takes no edits", async () => {
  await renderWithRouter(<BodyChanges before={blocks(p("Dry at 60 degrees"))} after={blocks(p("Dry at 40 degrees"))} />)
  const body = await screen.findByLabelText("Body")
  expect(body).toHaveAttribute("contenteditable", "false")
  expect(body.querySelector("del.bn-deleted")).toHaveTextContent("60")
  expect(body.querySelector("ins.bn-inserted")).toHaveTextContent("40")
})

test("a term mark compares as the text it shows, linked", async () => {
  const [before, after] = ["See the [[Blank sample|blank]] jar", "See the [[Blank sample|blank]] glass jar"].map((text) => blocks(p(text)))
  await renderWithRouter(<BodyChanges before={before} after={after} />, { path: "/projects/p1/rule/11" })
  const body = await screen.findByLabelText("Body")
  expect(body).toHaveTextContent("See the blank glass jar")
  expect([...body.querySelectorAll("ins, del")].map((el) => el.textContent.trim())).toEqual(["glass"])
  expect(screen.getByRole("link", { name: "blank" })).toHaveAttribute("href", "/projects/p1/term/blank-sample")
})

test("a text with sections starts with the list of those that changed, and can show them alone", async () => {
  const text = (...bodies: string[]) => blocks(...bodies.flatMap((body, i) => [{ type: "heading", props: { level: 2, anchor: `sec-${i + 1}` }, content: [{ type: "text", text: `${i + 1}. Part`, styles: {} }] }, p(body)]))
  await renderWithRouter(<BodyChanges before={text("One", "Two", "Three")} after={text("One", "Two and a half", "Three")} />)
  expect(await screen.findByText("1 of 3 sections changed")).toBeInTheDocument()
  const list = within(screen.getByRole("list", { name: "Changed sections" }))
  expect(list.getAllByRole("link").map((link) => [link.textContent, link.getAttribute("href")])).toEqual([["2. Part", "#sec-2"]])
  const body = document.querySelector(".bn-changes")!
  await userEvent.click(screen.getByRole("button", { name: "Show only the changed sections" }))
  expect(body).toHaveClass("bn-only-changed")
  await userEvent.click(screen.getByRole("button", { name: "Show the whole text" }))
  expect(body).not.toHaveClass("bn-only-changed")
})

test("a link to a section that is hidden shows the whole text again", async () => {
  const text = (...bodies: string[]) => blocks(...bodies.flatMap((body, i) => [{ type: "heading", props: { level: 2, anchor: `sec-${i + 1}` }, content: [{ type: "text", text: `${i + 1}. Part`, styles: {} }] }, p(body)]))
  const { router } = await renderWithRouter(<BodyChanges before={text("One", "Two")} after={text("One", "Two and a half")} />)
  await userEvent.click(await screen.findByRole("button", { name: "Show only the changed sections" }))
  const go = (hash: string) => act(() => router.navigate({ to: ".", hash } as never))
  await go("sec-2")
  expect(screen.getByRole("button", { name: "Show the whole text" })).toBeInTheDocument()
  await go("sec-1")
  expect(await screen.findByRole("button", { name: "Show only the changed sections" })).toBeInTheDocument()
})

test("many changed sections are listed a few at a time", async () => {
  const text = (body: string) => blocks(...Array.from({ length: 12 }, (_, i) => [{ type: "heading", props: { level: 2, anchor: `sec-${i}` }, content: [{ type: "text", text: `Part ${i}`, styles: {} }] }, p(body)]).flat())
  await renderWithRouter(<BodyChanges before={text("Dry at 60")} after={text("Dry at 40")} />)
  const list = within(await screen.findByRole("list", { name: "Changed sections" }))
  expect(list.getAllByRole("link")).toHaveLength(8)
  // Every section changed, so there is nothing to hide
  expect(screen.queryByRole("button", { name: /only the changed/ })).not.toBeInTheDocument()
  await userEvent.click(screen.getByRole("button", { name: "List all 12" }))
  expect(list.getAllByRole("link")).toHaveLength(12)
})

test("says so when nothing a reader sees has changed", async () => {
  await renderWithRouter(<BodyChanges before={blocks(p("Same"))} after={blocks(p("Same"))} />)
  expect(await screen.findByText("The text did not change.")).toBeInTheDocument()
  expect(screen.getByLabelText("Body")).toHaveTextContent("Same")
})

test.each([
  ["the old text could not be loaded", null],
  ["the comparison throws", blocks({ type: "no-such-block" })],
])("shows the new text when %s", async (_, before) => {
  const logged = vi.spyOn(console, "error").mockImplementation(() => {})
  await renderWithRouter(<BodyChanges before={before} after={blocks(p("The new text"))} />)
  expect(await screen.findByText("The changes could not be shown. This is the new text.")).toBeInTheDocument()
  expect(screen.getByLabelText("Body")).toHaveTextContent("The new text")
  expect(logged).toHaveBeenCalledTimes(before ? 1 : 0)
})
