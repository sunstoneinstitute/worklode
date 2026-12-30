import { fireEvent, screen, waitFor, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

/** The rows' refs, once the table shows the wanted ones */
async function refs(...want: string[]) {
  await waitFor(() => {
    const rows = within(screen.getByRole("table", { name: "Documents" })).getAllByRole("row").slice(1)
    expect(rows.map((row) => within(row).getAllByRole("link")[0].textContent)).toEqual(want)
  })
}

describe("/docs", () => {
  it("lists every project's current documents, each linked at its own page", async () => {
    await renderApp("/docs")
    await refs("WL-SPEC-3", "WL-SPEC-4", "WL-PLAN-5", "DP-SPEC-1")
    const row = within(screen.getByRole("row", { name: /WL-SPEC-4/ }))
    expect(row.getByRole("link", { name: "WL-SPEC-4" })).toHaveAttribute("href", "/projects/p1/spec/4")
    expect(row.getByRole("link", { name: "Icon set" })).toHaveAttribute("href", "/projects/p1/spec/4")
    expect(row.getByRole("link", { name: "Worklode" })).toHaveAttribute("href", "/projects/p1")
    expect(row.getByText("accepted")).toBeInTheDocument()
    expect(row.getByText("2")).toBeInTheDocument()
    expect(screen.getByRole("status")).toHaveTextContent("4 documents")
  })

  it("marks Knowledge as the one current destination", async () => {
    await renderApp("/docs")
    await screen.findByRole("table")
    // The mobile menu's list is the other nav; only one of the two ever shows
    const nav = within(screen.getByRole("navigation", { name: "Primary" }))
    expect(nav.getAllByRole("link", { current: "page" }).map((link) => link.textContent)).toEqual(["Knowledge"])
    expect(within(screen.getByRole("main")).queryByRole("link", { current: "page" })).not.toBeInTheDocument()
  })

  it("filters by status, keeping it in the URL", async () => {
    const { router } = await renderApp("/docs")
    const status = within(await screen.findByRole("group", { name: "Status" }))
    expect(status.getAllByRole("button").map((b) => b.textContent)).toEqual(
      ["Current", "Draft", "Accepted", "Stale", "Superseded", "Withdrawn", "Executed", "All"])
    expect(status.getByRole("button", { name: "Current" })).toHaveAttribute("aria-pressed", "true")

    fireEvent.click(status.getByRole("button", { name: "Executed" }))
    await refs("WL-PLAN-6")
    expect(router.state.location.search).toEqual({ status: "executed" })
    fireEvent.click(screen.getByRole("button", { name: "All" }))
    await refs("WL-SPEC-3", "WL-SPEC-4", "WL-PLAN-5", "WL-PLAN-6", "DP-SPEC-1")
    fireEvent.click(screen.getByRole("button", { name: "Withdrawn" }))
    expect(await screen.findByText("No documents with this status.")).toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "Current" }))
    await refs("WL-SPEC-3", "WL-SPEC-4", "WL-PLAN-5", "DP-SPEC-1")
    expect(router.state.location.search).toEqual({})
  })

  it.each([
    ["?status=all&kind=plan", ["WL-PLAN-5", "WL-PLAN-6"]],
    ["?project=p2", ["DP-SPEC-1"]],
    ["?owner=ada", ["WL-SPEC-3"]],
    ["?q=launch%20plan", ["WL-SPEC-3", "WL-PLAN-5"]],
    ["?status=", ["WL-SPEC-3", "WL-SPEC-4", "WL-PLAN-5", "WL-PLAN-6", "DP-SPEC-1"]],
  ])("reads its filters from %s", async (query, want) => {
    await renderApp(`/docs${query}`)
    await refs(...want)
  })

  it("narrows the rows as you type, and says when nothing matches", async () => {
    const { router } = await renderApp("/docs")
    fireEvent.change(await screen.findByRole("searchbox", { name: "Search documents" }), { target: { value: "icon" } })
    await refs("WL-SPEC-4")
    expect(router.state.location.search).toEqual({ q: "icon" })
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "nothing like it" } })
    expect(await screen.findByText("No documents match.")).toBeInTheDocument()
  })

  it("says when there are no documents, and when they cannot be read", async () => {
    server.use(http.get("/api/v1/docs", () => HttpResponse.json({ docs: [], statuses: ["draft"] })))
    const { unmount } = await renderApp("/docs")
    expect(await screen.findByText("No current documents. Specs and plans land here as they are authored.")).toBeInTheDocument()
    unmount()
    server.use(http.get("/api/v1/docs", () => HttpResponse.json({ error: "boom" }, { status: 500 })))
    await renderApp("/docs")
    expect(await screen.findByText("Couldn't load the documents.")).toBeInTheDocument()
  })

  it("links the Drift board for an admin only", async () => {
    db.me = { ...db.me, admin: true }
    const { unmount } = await renderApp("/docs")
    expect(await screen.findByRole("link", { name: "Drift board" })).toHaveAttribute("href", "/drift")
    unmount()
    db.me = { ...db.me, admin: false }
    await renderApp("/docs")
    await screen.findByRole("table")
    expect(screen.queryByRole("link", { name: "Drift board" })).not.toBeInTheDocument()
  })
})
