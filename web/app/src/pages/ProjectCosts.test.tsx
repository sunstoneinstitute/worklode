import { fireEvent, screen, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { MergedTasks } from "@/api/types"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

beforeEach(() => vi.setSystemTime(new Date(Date.UTC(2026, 10, 1, 12))))
afterEach(() => {
  vi.useRealTimers()
  server.events.removeAllListeners()
})

function cells(row: HTMLElement) {
  return within(row).getAllByRole("cell").map((c) => c.textContent)
}

/** Records the query string of every merged-tasks read */
function recordReads() {
  const reads: string[] = []
  server.events.on("request:start", ({ request }) => {
    const url = new URL(request.url)
    if (url.pathname.endsWith("/merged-tasks")) reads.push(url.search)
  })
  return reads
}

describe("/projects/$projectId/costs", () => {
  it("shows the recommended setup per kind with its limit and reason", async () => {
    await renderApp("/projects/p1/costs")
    const section = await screen.findByRole("region", { name: "Recommended setups" })
    expect(cells(await within(section).findByRole("row", { name: /^feature/ }))).toEqual([
      "feature",
      "claude-code/model-base/high",
      "10 points (default)",
      "example reason: no cheaper setup is proven yet",
    ])
    expect(cells(within(section).getByRole("row", { name: /^bug/ }))).toEqual(["bug", "-", "5 points (set)", "no trials of bug tasks yet"])
  })

  it("lists each task, and never a cost of 0 for one nobody reported usage for", async () => {
    const reads = recordReads()
    await renderApp("/projects/p1/costs")
    const table = await screen.findByRole("table", { name: "Merged tasks" })
    expect(cells(within(table).getByRole("row", { name: /WL-13/ }))).toEqual([
      "WL-13", "Example feature", "feature", "2026-10-30", "#101", "$10.00",
      "claude-code/model-base/high", "claude-code/model-base/high", "failed", "fixed by WL-14",
    ])
    expect(cells(within(table).getByRole("row", { name: /WL-12/ })).slice(5, 8)).toEqual([
      "over $1.00", "claude-code/model-base/high, claude-code/model-new/low", "claude-code/model-new/low (chosen)",
    ])
    expect(cells(within(table).getByRole("row", { name: /WL-11/ })).slice(4)).toEqual(["-", "no telemetry", "-", "-", "unknown", "-"])
    expect(screen.getByText(/No price on file for model-new: 1 of these tasks/)).toBeInTheDocument()
    // The last 30 days, as the CLI
    expect(reads).toEqual(["?from=2026-10-02"])
  })

  it("puts a kind's totals before and from the chosen day side by side", async () => {
    const merged: MergedTasks = {
      project: "p1",
      currency: "USD",
      split: "2026-10-15",
      periods: [
        { label: "all", totals: [{ kind: "", tasks: 3 }, { kind: "bug", tasks: 3 }] },
        { label: "before", totals: [{ kind: "", tasks: 1, covered: 1, cost_per_task: "4", cost_median: "4", first_checks_known: 1, first_checks_passed: 0 }] },
        { label: "after", totals: [{ kind: "", tasks: 2, covered: 1, cost_per_task: "2", cost_median: "2" }, { kind: "bug", tasks: 2 }] },
      ],
      tasks: [{ task: "WL-9", title: "T", telemetry: "none" }],
    }
    server.use(http.get("/api/v1/projects/:id/merged-tasks", () => HttpResponse.json(merged)))
    const reads = recordReads()
    await renderApp("/projects/p1/costs?from=2026-09-01")
    fireEvent.change(await screen.findByLabelText("Compare before and from"), { target: { value: "2026-10-15" } })

    const rows = within(await screen.findByRole("table", { name: "Totals by kind" })).getAllByRole("row").slice(1)
    expect(rows.map(cells)).toEqual([
      ["all", "before 2026-10-15", "1", "1 of 1", "$4.00", "$4.00", "0% (0 of 1)", "0", "0"],
      ["all", "from 2026-10-15", "2", "1 of 2", "$2.00", "$2.00", "-", "0", "0"],
      ["bug", "before 2026-10-15", "0", "0 of 0", "-", "-", "-", "0", "0"],
      ["bug", "from 2026-10-15", "2", "0 of 2", "-", "-", "-", "0", "0"],
    ])
    await vi.waitFor(() => expect(reads).toEqual(["?from=2026-09-01", "?from=2026-09-01&split=2026-10-15"]))
  })

  it("starts the window 30 days before the split", async () => {
    const reads = recordReads()
    await renderApp("/projects/p1/costs?split=2026-08-31")
    await screen.findByRole("table", { name: "Totals by kind" })
    expect(reads).toEqual(["?from=2026-08-01&split=2026-08-31"])
  })

  it("says when the window holds no merged task", async () => {
    await renderApp("/projects/p2/costs")
    expect(await screen.findByText("No merged tasks in this window")).toBeInTheDocument()
  })
})
