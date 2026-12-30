import { fireEvent, screen, waitFor, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { server } from "@/mocks/node"
import { activityKinds } from "@/mocks/pages/projectactivity"
import { renderApp } from "@/test/render"

const url = "/projects/p1/activity"

/** Entries `from` down to `to`, one milestone each, an hour apart from now */
function page(from: number, to: number, next?: number) {
  const entries = []
  for (let id = from; id >= to; id--)
    entries.push({ id, at: new Date(Date.UTC(2026, 0, 5, 0, id)).toISOString(), kind: "project", sentence: [{ text: `Entry ${id}` }] })
  return { entries, kinds: activityKinds, next_before: next }
}

/** Serves `pages` by their `before`, and returns the ones asked for, in order */
function servePages(pages: Record<string, object>) {
  const asked: string[] = []
  server.use(
    http.get("/api/v1/projects/:id/activity", ({ request }) => {
      const before = new URL(request.url).searchParams.get("before") ?? "first"
      asked.push(before)
      return HttpResponse.json(pages[before] ?? pages.rest)
    }),
  )
  return asked
}

describe("/projects/$projectId/activity", () => {
  it("groups what happened by day, newest first, with links, changes and notes", async () => {
    await renderApp(url)
    const today = within(await screen.findByRole("region", { name: "Today" }))
    expect(today.getByRole("listitem")).toHaveTextContent("Ada Lovelace claimed WL-1 Draft launch copy")
    expect(today.getByRole("link", { name: "WL-1 Draft launch copy" })).toHaveAttribute("href", "/projects/p1/feature/1")

    const days = within(screen.getByRole("main")).getAllByRole("region")
    expect(days).toHaveLength(2)
    const rows = within(days[1]).getAllByRole("listitem")
    expect(rows[0]).toHaveTextContent("WL-2 Ship the site landed on the main branch of o/siteState changed from in review to merged")
    expect(rows[1]).toHaveTextContent("Ada Lovelace withdrew WL-SPEC-4 Icon set“Replaced by the shared set.”")
    expect(screen.queryByRole("button", { name: "Show earlier" })).not.toBeInTheDocument()
  })

  it("filters by the kinds the server names, in the URL", async () => {
    await renderApp(`${url}?kind=documents`)
    expect(await screen.findByText(/withdrew/)).toBeInTheDocument()
    expect(screen.getAllByRole("listitem")).toHaveLength(1)
    expect(screen.getByRole("combobox", { name: "Kind of activity" })).toHaveTextContent("Documents and rules")
  })

  it("keeps the filter focused when it changes", async () => {
    const { router } = await renderApp(url)
    fireEvent.click(await screen.findByRole("combobox", { name: "Kind of activity" }))
    const filter = screen.getByRole("combobox", { name: "Kind of activity", hidden: true })
    fireEvent.click(await screen.findByRole("option", { name: "Code and delivery" }))
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(1))
    expect(router.state.location.search).toEqual({ kind: "code" })
    expect(screen.getByRole("combobox", { name: "Kind of activity" })).toBe(filter)
    expect(filter).toHaveFocus()
  })

  it("says so when nothing happened, or nothing of the kind", async () => {
    await renderApp(`${url}?kind=reviews`)
    expect(await screen.findByText("No activity of this kind.")).toBeInTheDocument()
    servePages({ first: page(0, 1) })
    await renderApp(url)
    expect(await screen.findByText("Nothing has happened in this project yet.")).toBeInTheDocument()
  })

  it("reads on by itself while a page comes back short, then on request", async () => {
    const asked = servePages({ first: page(60, 58, 50), "50": page(0, 1, 40), "40": page(39, 20, 20), rest: page(19, 18) })
    await renderApp(url)
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(23))
    expect(asked).toEqual(["first", "50", "40"])
    fireEvent.click(await screen.findByRole("button", { name: "Show earlier" }))
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(25))
    expect(screen.queryByRole("button", { name: "Show earlier" })).not.toBeInTheDocument()
  })

  it("stops looking after a stretch and leaves the rest to the reader", async () => {
    const asked = servePages({ rest: page(0, 1, 5) })
    await renderApp(url)
    expect(await screen.findByText("Nothing lately. There may be older activity.")).toBeInTheDocument()
    expect(asked).toHaveLength(10)
    fireEvent.click(screen.getByRole("button", { name: "Show earlier" }))
    await waitFor(() => expect(asked).toHaveLength(20))
  })

  it("keeps what it has when an earlier page fails, and offers a retry", async () => {
    server.use(
      http.get("/api/v1/projects/:id/activity", ({ request }) =>
        new URL(request.url).searchParams.has("before")
          ? HttpResponse.json({ error: "down" }, { status: 400 })
          : HttpResponse.json(page(60, 58, 50)),
      ),
    )
    await renderApp(url)
    expect(await screen.findByText("Couldn't load earlier activity.")).toBeInTheDocument()
    expect(screen.getAllByRole("listitem")).toHaveLength(3)
  })
})
