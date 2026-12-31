import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { describe, expect, it } from "vitest"
import { server } from "@/mocks/node"
import { planning } from "@/mocks/pages/planning"
import { renderApp } from "@/test/render"

const path = "/projects/p1/milestones"
const section = (name: string) => screen.findByRole("region", { name })

describe("/projects/$projectId/milestones", () => {
  it("shows each milestone in order with its progress, tasks and deliverables", async () => {
    await renderApp(path)
    const review = await section("Internal review")
    expect(within(screen.getByRole("main")).getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["Internal review", "Publication"])
    expect(review).toHaveAttribute("id", "WL-MILE-1")
    expect(review).toHaveTextContent("WL-MILE-1 · 1 of 2 tasks closed · 1 of 1 deliverable live")

    const [, draft, check] = within(within(review).getByRole("table", { name: "Internal review tasks" })).getAllByRole("row")
    await waitFor(() => expect(draft).toHaveTextContent("WL-1Draft launch copyin progressStig Bakken"))
    expect(within(draft).getByRole("link", { name: "WL-1" })).toHaveAttribute("href", "/tasks/WL-1")
    expect(check).toHaveTextContent("unassigned")
    const [data] = within(within(review).getByRole("list", { name: "Internal review deliverables" })).getAllByRole("listitem")
    expect(data).toHaveTextContent("Casualty datapackage")

    const publication = await section("Publication")
    expect(publication).toHaveTextContent("0 of 0 tasks closed · 0 of 0 deliverables live")
    expect(publication).toHaveTextContent("Nothing is attached to this milestone yet.")
    expect(publication).toHaveTextContent("This milestone depends on no deliverable.")
  })

  it("links a reference to its own project, with what was reported about it", async () => {
    await renderApp(path)
    const review = await section("Internal review")
    const [, glacier] = within(within(review).getByRole("table", { name: "Deliverables Internal review depends on" })).getAllByRole("row")
    expect(glacier).toHaveTextContent("DP-DEL-1Glacier tabledeclared")
    expect(within(glacier).getByRole("link", { name: "DP-DEL-1" })).toHaveAttribute("href", "/projects/p2/deliverables#DP-DEL-1")
  })

  it("says what a milestone is when there is none", async () => {
    await renderApp("/projects/p2/milestones")
    expect(await screen.findByText(/^No milestones yet\./)).toBeInTheDocument()
  })

  it("adds a reference typed with spaces around it, and clears the field", async () => {
    const user = userEvent.setup()
    await renderApp(path)
    const publication = await section("Publication")
    const field = within(publication).getByLabelText("Add a deliverable it depends on")
    await user.type(field, "  WL-DEL-1 {Enter}")
    expect(await within(publication).findByRole("link", { name: "WL-DEL-1" })).toBeInTheDocument()
    expect(field).toHaveValue("")
    expect(planning.references["WL-MILE-2"]).toEqual(["WL-DEL-1"])
  })

  it("shows a refusal under its own field and keeps what was typed", async () => {
    const user = userEvent.setup()
    await renderApp(path)
    const review = await section("Internal review")
    const field = within(review).getByLabelText("Add a deliverable it depends on")
    await user.type(field, "COW-DEL-404{Enter}")
    expect(await screen.findByRole("alert")).toHaveTextContent("No deliverable with that id. Check the id, or declare it first.")
    expect(field).toHaveAccessibleDescription(/No deliverable with that id/)
    expect(field).toHaveValue("COW-DEL-404")
    await user.type(field, "4")
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()

    server.use(http.post("/api/v1/references", () => HttpResponse.json({ error: "There is no milestone WL-MILE-1." }, { status: 404 })))
    await user.click(within(review).getByRole("button", { name: "Add" }))
    await waitFor(() => expect(within(review).getByRole("alert")).toHaveTextContent("There is no milestone WL-MILE-1."))
  })
})
