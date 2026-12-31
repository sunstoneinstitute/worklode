import { screen, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { server } from "@/mocks/node"
import { driftBoard } from "@/mocks/pages/drift"
import { renderApp } from "@/test/render"

function answer(patch: Partial<typeof driftBoard>) {
  server.use(http.get("/api/v1/drift/board", () => HttpResponse.json({ ...driftBoard, ...patch })))
}

function cells(table: string) {
  return within(screen.getByRole("table", { name: table }))
    .getAllByRole("row")
    .slice(1)
    .map((row) => within(row).getAllByRole("cell").map((cell) => cell.textContent))
}

describe("/drift (WL-REQ-1362)", () => {
  it("shows the backbone's half and the graph's", async () => {
    await renderApp("/drift")
    expect(await screen.findByRole("heading", { level: 1, name: "Drift" })).toBeInTheDocument()
    await screen.findByRole("table", { name: "Ready to start" })
    expect(cells("Ready to start")).toEqual([
      ["WL-1Draft launch copy", "high", "usability", "2", "1", "yes"],
      ["WL-3Map every weather station", "low", "", "0", "0", "no"],
    ])
    expect(cells("Longest chain")).toEqual([["WL-1Draft launch copy", "1", "2"], ["WL-2", "2", "0"]])
    expect(screen.getByText("cycle").parentElement).toHaveTextContent("none of them can start:WL-7,WL-8")
    expect(cells("In the code, not in the design")).toEqual([["worklode/internal/ui", "worklode/internal/api"]])
    expect(cells("In the design, not in the code")).toEqual([["pipeline/ingest", "pipeline/warehouse"]])
    expect(cells("Without a document")).toEqual([["site/charts", ""], ["sunstoneinstitute/pipeline", "jobs/daily.py"]])
  })

  it("is under Knowledge, and offers no act", async () => {
    await renderApp("/drift")
    await screen.findByRole("table", { name: "Without a document" })
    // The mobile menu's list is the other nav; only one of the two ever shows
    const nav = within(screen.getByRole("navigation", { name: "Primary" }))
    expect(nav.getAllByRole("link", { current: "page" }).map((link) => link.textContent)).toEqual(["Knowledge"])
    expect(within(screen.getByRole("main")).queryByRole("link", { current: "page" })).not.toBeInTheDocument()
    expect(within(screen.getByRole("main")).queryByRole("button")).not.toBeInTheDocument()
  })

  it("says None rather than nothing", async () => {
    answer({ frontier: [], critical_path: { max_depth: 0, tasks: [] }, violations: [], stale_intent: [], gaps: [] })
    await renderApp("/drift")
    expect(await screen.findByText("Nothing is ready.")).toBeInTheDocument()
    expect(screen.getByText("No open task waits for another.")).toBeInTheDocument()
    expect(screen.getAllByText("None.")).toHaveLength(3)
  })

  it.each([
    ["not_configured", /knowledge graph is not configured.*LODE_GRAPHSERVER_URL/],
    ["unavailable", /knowledge graph did not answer/],
  ])("keeps the backbone's half when the graph is %s, and never says None", async (graph, reason) => {
    answer({ graph, violations: [], stale_intent: [], gaps: [] })
    await renderApp("/drift")
    expect(await screen.findByRole("table", { name: "Ready to start" })).toBeInTheDocument()
    expect(screen.getByRole("region", { name: "Where code and design disagree" })).toHaveTextContent(reason)
    expect(screen.queryByText("None.")).not.toBeInTheDocument()
  })
})
