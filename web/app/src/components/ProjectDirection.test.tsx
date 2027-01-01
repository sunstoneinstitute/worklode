import { screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import { ProjectDirection } from "@/components/ProjectDirection"
import { server } from "@/mocks/node"
import { emptyCockpit, fullCockpit } from "@/mocks/pages/projectcockpit"
import { renderWithRouter } from "@/test/render"

function serve(change: Partial<ReturnType<typeof fullCockpit>>) {
  server.use(http.get("/api/v1/projects/p1/cockpit", () => HttpResponse.json({ ...emptyCockpit("p1", "Worklode", "WL"), ...change })))
}

describe("ProjectDirection (WL-REQ-336)", () => {
  it("shows the active rally, how far it is and what is left", async () => {
    await renderWithRouter(<ProjectDirection projectId="p1" />)
    const rally = within(await screen.findByRole("region", { name: "Rally" }))
    expect(rally.getByRole("link", { name: "Ship the launch page" })).toHaveAttribute("href", "/tasks/WL-30")
    expect(rally.getByText("1 of 3 tasks done")).toBeInTheDocument()
    const left = within(rally.getByRole("list", { name: "Still to finish in the rally" }))
    expect(left.getAllByRole("listitem").map((item) => item.textContent)).toEqual(["WL-1Draft launch copy", "WL-2Audit icon set"])
    expect(left.getByRole("link", { name: "WL-1" })).toHaveAttribute("href", "/tasks/WL-1")
  })

  it("keeps a long rally short, with the rest one click away", async () => {
    const open = Array.from({ length: 7 }, (_, i) => ({ id: `WL-${i + 1}`, title: `Task ${i + 1}`, url: `/tasks/WL-${i + 1}` }))
    serve({ rally: { id: "WL-30", title: "Big push", url: "/tasks/WL-30", done: 0, total: 7, open } })
    const user = userEvent.setup()
    await renderWithRouter(<ProjectDirection projectId="p1" />)
    expect(within(await screen.findByRole("list", { name: "Still to finish in the rally" })).getAllByRole("listitem")).toHaveLength(5)
    await user.click(screen.getByText("2 more to finish"))
    expect(within(screen.getByRole("list", { name: "Still to finish in the rally, the rest" })).getByText("Task 7")).toBeVisible()
  })

  it("says so when nothing in the rally is left, or nothing was added", async () => {
    serve({ rally: { id: "WL-30", title: "Big push", url: "/tasks/WL-30", done: 1, total: 1, open: [] } })
    const { unmount } = await renderWithRouter(<ProjectDirection projectId="p1" />)
    expect(await screen.findByText("Every task in it is done.")).toBeInTheDocument()
    expect(screen.getByText("1 of 1 task done")).toBeInTheDocument()
    unmount()

    serve({ rally: { id: "WL-30", title: "Big push", url: "/tasks/WL-30", done: 0, total: 0, open: [] } })
    await renderWithRouter(<ProjectDirection projectId="p1" />)
    expect(await screen.findByText("It has no tasks yet.")).toBeInTheDocument()
  })

  it("shows the focus note with who pinned it and when, and a note nobody signed", async () => {
    const { unmount } = await renderWithRouter(<ProjectDirection projectId="p1" />)
    const focus = await screen.findByRole("region", { name: "Focus" })
    expect(focus).toHaveTextContent("Get the launch copy signed off.")
    expect(focus).toHaveTextContent("Pinned by Ada Lovelace · 2026-10-20 08:15")
    unmount()

    serve({ pinned_focus: { note: "Solo note", pinned_at: "2026-10-20T08:15:00Z" } })
    await renderWithRouter(<ProjectDirection projectId="p1" />)
    expect(await screen.findByRole("region", { name: "Focus" })).toHaveTextContent("Pinned · 2026-10-20 08:15")
    expect(screen.queryByRole("region", { name: "Rally" })).not.toBeInTheDocument()
  })

  it("reports a failed load once, with Retry", async () => {
    server.use(http.get("/api/v1/projects/p1/cockpit", () => HttpResponse.json({ error: "down" }, { status: 500 }), { once: true }))
    const user = userEvent.setup()
    await renderWithRouter(<ProjectDirection projectId="p1" />)
    expect(await screen.findByRole("alert")).toHaveTextContent("Couldn't load the rally, focus, agents, next decision and documents waiting for you.")
    await user.click(screen.getByRole("button", { name: "Retry" }))
    expect(await screen.findByRole("region", { name: "Rally" })).toBeInTheDocument()
  })
})
