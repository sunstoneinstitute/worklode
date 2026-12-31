import { screen } from "@testing-library/react"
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
