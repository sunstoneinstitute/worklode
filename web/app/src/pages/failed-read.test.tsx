import { act, screen, waitFor } from "@testing-library/react"
import type { QueryClient } from "@tanstack/react-query"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { docPages } from "@/mocks/pages/document"
import { renderApp } from "@/test/render"

// ProseMirror measures text and BlockNote's side menu hit-tests the pointer,
// neither of which jsdom lays out
beforeAll(() => {
  for (const proto of [Range.prototype, Text.prototype]) {
    Object.assign(proto, { getClientRects: () => [], getBoundingClientRect: () => new DOMRect() })
  }
  Object.assign(document, { elementFromPoint: () => null, elementsFromPoint: () => [] })
})
beforeEach(() => {
  db.rules.push({ id: 7, ref: "WL-REQ-7", project: "p1", heading: "Seven", kind: "requirement", status: "draft", version: 1, body: "rule text\n", arranged_in: [{ doc: 2 }] })
  db.reviews.push({ id: 7, subject: "doc", doc: 1, subject_title: "Launch plan", state: "open", round: 0, opened_by: "ada", opened_at: "2026-10-30T09:00:00Z", reviewers: ["stig"], rounds: [], threads: [] })
})
afterEach(() => localStorage.clear())

/** Reads everything on the page again from a server that answers with errors */
async function readAgain(queryClient: QueryClient) {
  await waitFor(() => expect(queryClient.isFetching()).toBe(0))
  server.use(http.get("/api/v1/*", () => HttpResponse.json({ error: "the server is restarting" }, { status: 500 })))
  await act(() => queryClient.refetchQueries({ type: "active" }))
  const active = () => queryClient.getQueryCache().findAll({ type: "active" })
  await waitFor(() => expect(active().filter((query) => query.state.status === "success")).toEqual([]))
  // The page has been told
  await act(async () => {})
}

/** Every page that read its data and then reads it again, by what it shows once it has it */
const pages: { path: string; shows: () => Promise<HTMLElement>; box?: string }[] = [
  { path: "/projects/p1/tasks", shows: () => screen.findByRole("row", { name: /Draft launch copy/ }), box: "New task title" },
  { path: "/tasks", shows: () => screen.findByRole("row", { name: /Draft launch copy/ }), box: "New task title" },
  { path: "/projects/p1/documents?tab=files", shows: () => screen.findByRole("table"), box: "New document name" },
  { path: "/projects/p1/documents?tab=specs", shows: () => screen.findByRole("row", { name: /WL-SPEC-3/ }) },
  { path: "/projects/p1/documents?tab=rules", shows: () => screen.findByRole("link", { name: "WL-REQ-10" }) },
  { path: "/projects/p1", shows: async () => (await screen.findAllByRole("heading", { name: "Past Due Tasks" }))[0] },
  { path: "/projects/p1/deliverables/new", shows: () => screen.findByRole("textbox", { name: "Name" }), box: "Name" },
  { path: "/projects/p1/reviews/7", shows: () => screen.findByRole("heading", { name: "Review 7: Launch plan" }) },
  { path: "/projects/p1/rule/7/edit", shows: () => screen.findByRole("textbox", { name: "Body" }), box: "Body" },
  { path: "/projects/p1/feature/1/edit", shows: () => screen.findByRole("textbox", { name: "Title" }), box: "Title" },
  { path: "/projects", shows: () => screen.findByRole("link", { name: "Worklode" }) },
  { path: "/ideas", shows: () => screen.findByRole("link", { name: "Map every weather station" }) },
  { path: "/ideas/idea_000000000001/edit", shows: () => screen.findByRole("textbox", { name: "Title" }), box: "Title" },
  { path: "/ideas/idea_000000000001/intake", shows: () => screen.findByRole("heading", { name: "Glacier retreat explainer" }) },
]

describe("a page whose data is read again without success", () => {
  it.each(pages)("$path stays, with what was typed on it", async ({ path, shows, box }) => {
    const { queryClient } = await renderApp(path)
    const shown = await shows()
    const typed = "typed so far"
    if (box) await userEvent.type(screen.getByRole("textbox", { name: box }), typed)
    await readAgain(queryClient)
    expect(shown).toBeInTheDocument()
    expect(screen.queryByText(/Couldn't load/)).not.toBeInTheDocument()
    if (!box) return
    const now = screen.getByRole("textbox", { name: box })
    expect((now as HTMLInputElement).value ?? now.textContent).toContain(typed)
  })

  it("the changes of a document stay", async () => {
    Object.assign(docPages[0], { status: "draft", compare: { from: 1, to: 2 } })
    const { queryClient } = await renderApp("/projects/p1/spec/4")
    const changes = () => document.querySelector("del.bn-deleted")
    await waitFor(() => expect(changes()).toHaveTextContent("Three"))
    await readAgain(queryClient)
    expect(changes()).toHaveTextContent("Three")
  })
})
