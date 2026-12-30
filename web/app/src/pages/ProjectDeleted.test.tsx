import { screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { describe, expect, it } from "vitest"
import { deleted } from "@/mocks/pages/deleted"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

async function rows(list: string) {
  return within(await screen.findByRole("list", { name: list })).getAllByRole("listitem")
}

describe("/projects/$projectId/deleted", () => {
  it("shows who deleted each task and document, when and why", async () => {
    await renderApp("/projects/p1/deleted")
    const [imported, tryOut] = await rows("Deleted tasks")
    expect(imported).toHaveTextContent("WL-90 Import the old backlog")
    expect(imported).toHaveTextContent("chore · low · in progress")
    expect(imported).toHaveTextContent("Deleted by ada · 2026-10-02 09:30")
    expect(imported).toHaveTextContent("Imported twice. This is the copy nobody worked on.")
    expect(within(imported).getByRole("link", { name: "WL-90" })).toHaveAttribute("href", "/tasks/WL-90")
    expect(tryOut).toHaveTextContent("Deleted · 2026-10-01 08:00")
    expect(tryOut).toHaveTextContent("No justification was recorded.")

    const [plan] = await rows("Deleted documents")
    expect(plan).toHaveTextContent("WL-SPEC-9 Launch plan, first try")
    expect(plan).toHaveTextContent("009-launch-plan")
    expect(plan).toHaveTextContent("spec · draft")
    expect(plan).toHaveTextContent("Deleted by stig · 2026-10-03 12:00")
    // By its own id: a live document may have taken the number since
    expect(within(plan).getByRole("link", { name: "WL-SPEC-9" })).toHaveAttribute("href", "/docs/90")
  })

  it("says so when nothing is deleted", async () => {
    await renderApp("/projects/p2/deleted")
    expect(await screen.findByText("No deleted tasks in this project.")).toBeInTheDocument()
    expect(await screen.findByText("No deleted documents in this project.")).toBeInTheDocument()
  })

  it("restores a task after a confirm, and it leaves the list", async () => {
    const user = userEvent.setup()
    await renderApp("/projects/p1/deleted")
    const [imported] = await rows("Deleted tasks")
    await user.click(within(imported).getByRole("button", { name: "Restore" }))
    expect(deleted.tasks).toHaveLength(2)
    await user.click(within(within(imported).getByRole("group", { name: "Restore WL-90" })).getByRole("button", { name: "Confirm" }))
    expect(await screen.findByText("Restored WL-90")).toBeInTheDocument()
    expect(await rows("Deleted tasks")).toHaveLength(1)
    expect(deleted.tasks.map((t) => t.id)).toEqual(["WL-91"])
  })

  it("keeps a refused restore's reason beside its button", async () => {
    const user = userEvent.setup()
    const reason = "WL-SPEC-9 cannot be restored: another document has taken its number or its slug."
    server.use(http.post("/api/v1/docs/:id/undelete", () => HttpResponse.json({ error: reason }, { status: 409 })))
    await renderApp("/projects/p1/deleted")
    const [plan] = await rows("Deleted documents")
    await user.click(within(plan).getByRole("button", { name: "Restore" }))
    await user.click(within(plan).getByRole("button", { name: "Confirm" }))
    expect(await within(plan).findByRole("alert")).toHaveTextContent(reason)
  })

  it("still shows the reason when someone else restored the row first", async () => {
    const user = userEvent.setup()
    await renderApp("/projects/p1/deleted")
    const [plan] = await rows("Deleted documents")
    deleted.docs = []
    await user.click(within(plan).getByRole("button", { name: "Restore" }))
    await user.click(within(plan).getByRole("button", { name: "Confirm" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("There is no document 90 to restore.")
    expect(await screen.findByText("No deleted documents in this project.")).toBeInTheDocument()
  })
})
