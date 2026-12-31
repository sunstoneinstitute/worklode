import { screen, waitFor, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

describe("Inbox (WL-REQ-347)", () => {
  it("lists each bucket in the server's order, every item with its page, project and age", async () => {
    await renderApp("/inbox")
    const work = await screen.findByRole("region", { name: "Work assigned to you" })
    expect(screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["Reviews assigned to you1", "Work assigned to you2"])
    const items = within(work).getAllByRole("listitem")
    expect(items).toHaveLength(2)
    expect(within(items[0]).getByRole("link", { name: "WL-102 Choose the retention window" })).toHaveAttribute("href", "/projects/p1/decision/102")
    await waitFor(() => expect(items[0]).toHaveTextContent(/Worklode · \d+d ago/))
    expect(within(items[0]).getByRole("link", { name: "Worklode" })).toHaveAttribute("href", "/projects/p1")
    expect(within(items[0]).getByText(/ago$/)).toHaveAttribute("title", "2026-09-20 08:00 UTC")
    expect(screen.getByRole("link", { name: "Read a change's diff from GitHub" })).toHaveAttribute("href", "https://github.com/sunstoneinstitute/worklode/pull/12")
    // A title alone does not say which pull request it is
    expect(screen.getByRole("region", { name: "Reviews assigned to you" })).toHaveTextContent("sunstoneinstitute/worklode#12 · Worklode")
  })

  it("says so when nothing waits, with no empty heading", async () => {
    server.use(http.get("/api/v1/inbox", () => HttpResponse.json({ buckets: [] })))
    await renderApp("/inbox")
    expect(await screen.findByText("Nothing is waiting on you.")).toBeInTheDocument()
    expect(screen.queryByRole("heading", { level: 2 })).not.toBeInTheDocument()
  })
})
