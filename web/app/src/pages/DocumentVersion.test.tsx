import { screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import { docPages } from "@/mocks/pages/document"
import { renderApp } from "@/test/render"

const SPEC = "/projects/p1/spec/4"

test("an older version shows its own title and text and links to the current one", async () => {
  await renderApp(`${SPEC}/1`)
  expect(await screen.findByRole("heading", { level: 1, name: "Icons" })).toBeInTheDocument()
  expect(document.title).toBe("WL-SPEC-4 version 1 Icons · Worklode")
  expect(screen.getByText(/This is version 1/)).toHaveTextContent("This is version 1. The current version is 2. Back to the current version See what changed since")
  expect(screen.getByRole("link", { name: "Back to the current version" })).toHaveAttribute("href", SPEC)
  expect(await screen.findByText("Icons, wherever they are.")).toBeInTheDocument()
  expect(screen.queryByRole("button", { name: /Accept/ })).not.toBeInTheDocument()
  expect(screen.queryByRole("region", { name: "Comments" })).not.toBeInTheDocument()
})

test("the newest version says it is the current one", async () => {
  await renderApp(`${SPEC}/2`)
  expect(await screen.findByText(/This is the current version/)).toBeInTheDocument()
  expect(screen.getByRole("link", { name: "Open the document" })).toHaveAttribute("href", SPEC)
})

test("an older version is compared with the current one", async () => {
  const { router } = await renderApp(`${SPEC}/1`)
  await userEvent.click(await screen.findByRole("link", { name: "See what changed since" }))
  const body = await screen.findByRole("region", { name: "Body" })
  await waitFor(() => expect(body.querySelector("ins.bn-inserted")).toHaveTextContent("Two"))
  expect(body.querySelector("del.bn-deleted")).toHaveTextContent("Three")
  expect(router.state.location.href).toBe(`${SPEC}/2?from=1`)
  await userEvent.click(screen.getByRole("link", { name: "Show version 2 alone" }))
  await waitFor(() => expect(body.querySelector("ins")).toBeNull())
  expect(router.state.location.href).toBe(`${SPEC}/2`)
})

test("a version of a document with no address of its own is read by id", async () => {
  docPages.push({ ...docPages[1], id: 40, path: "/docs/40" })
  await renderApp("/docs/versions/40/1")
  expect(await screen.findByRole("heading", { level: 1, name: "Launch party" })).toBeInTheDocument()
  expect(screen.getByRole("link", { name: "Open the document" })).toHaveAttribute("href", "/docs/40")
})

test.each([`${SPEC}/9`, `${SPEC}/0`, `${SPEC}/x`, `${SPEC}/99999999999`, "/docs/versions/99/1"])("%s is not found", async (path) => {
  await renderApp(path)
  expect(await screen.findByRole("heading", { name: /not found/i })).toBeInTheDocument()
})
