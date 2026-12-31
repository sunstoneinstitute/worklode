import { screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import { renderApp } from "@/test/render"

const part = (name: string) => screen.findByRole("region", { name })

test("a term shows its definition, the rule and concept behind it, and what needs it", async () => {
  const { router } = await renderApp("/projects/p1/term/icon-font")
  const header = within((await screen.findByRole("heading", { level: 1, name: "Icon font" })).closest("header")!)
  expect(document.title).toBe("Icon font · Worklode")
  for (const text of ["accepted", "term", "icon-font", "https://worklode.io/ns/concept/icon-font"]) expect(header.getByText(text)).toBeInTheDocument()
  expect(header.queryByText("shared glossary")).not.toBeInTheDocument()
  expect(header.getByRole("link", { name: "WL-RULE-21" })).toHaveAttribute("href", "/projects/p1/rule/21")
  expect(within(await part("Definition")).getByLabelText("Body")).toHaveTextContent("A font whose letters are icons, see WL-RULE-11.")

  const needed = await part("Rules that use it")
  expect(needed).toHaveTextContent("WL-RULE-11 One icon font")
  await userEvent.click(within(needed).getByRole("link", { name: "WL-RULE-11" }))
  expect(router.state.location.pathname).toBe("/projects/p1/rule/11")
})

test("a term of the instance glossary says so and links to the rule in its own project", async () => {
  await renderApp("/projects/p1/term/blank-sample")
  await screen.findByRole("heading", { level: 1, name: "Blank sample" })
  expect(screen.getByText("shared glossary")).toBeInTheDocument()
  expect(screen.getByRole("link", { name: "GL-RULE-3" })).toHaveAttribute("href", "/projects/house-glossary/rule/3")
  expect(screen.queryByText("Concept")).not.toBeInTheDocument()
  expect(screen.getByText("This term has no definition text yet.")).toBeInTheDocument()
  expect(screen.getByText("No rule uses this term yet.")).toBeInTheDocument()
})

test("a term nothing defines is not found", async () => {
  await renderApp("/projects/p1/term/nope")
  expect(await screen.findByRole("heading", { name: /not found/i })).toBeInTheDocument()
})
