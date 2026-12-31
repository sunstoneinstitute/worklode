import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { describe, expect, it, vi } from "vitest"
import { server } from "@/mocks/node"
import { planning } from "@/mocks/pages/planning"
import { renderApp } from "@/test/render"

const path = "/projects/p1/deliverables"

async function row(list: string) {
  return within(await screen.findByRole("list", { name: list })).getAllByRole("listitem")[0]
}

/** The page's own headings; the project toolbar above it has one too */
const headings = () => within(screen.getByRole("main")).queryAllByRole("heading", { level: 2 }).map((h) => h.textContent)

/** Picks a state in the row's menu, then reports it */
async function report(target: HTMLElement, state: string) {
  const user = userEvent.setup()
  await user.click(within(target).getByRole("combobox"))
  await user.click(await screen.findByRole("option", { name: state }))
  await user.click(within(target).getByRole("button", { name: "Report" }))
  await user.click(within(target).getByRole("button", { name: "Confirm" }))
}

describe("/projects/$projectId/deliverables", () => {
  it("groups the deliverables by milestone and shows every fact about each", async () => {
    await renderApp(path)
    const data = await row("Deliverables of Internal review")
    expect(headings()).toEqual(["Internal review1", "No milestone1"])
    expect(data).toHaveAttribute("id", "WL-DEL-1")
    expect(data).toHaveTextContent("Casualty datapackage")
    expect(data).toHaveTextContent("Verified records. One row per event.")
    expect(data).toHaveTextContent("Checked at bigquery://proj.releases.casualties")
    expect(within(data).getByRole("link", { name: "https://example.org/casualties" })).toHaveAttribute("rel", "noreferrer")
    expect(data).toHaveTextContent("published")
    expect(data).toHaveTextContent("reported 2026-10-05 10:00")
    await waitFor(() => expect(data).toHaveTextContent("declared by Stig Bakken · 2026-10-01 09:00"))
    expect(data).not.toHaveTextContent("User-reported")

    const launch = await row("Deliverables with no milestone")
    expect(launch).toHaveTextContent("Recognised by the label worklode.deliverable=WL/launch-report")
    expect(launch).toHaveTextContent("declareddeclared 2026-10-02 09:00")
  })

  it("shows a flat list when no deliverable has a milestone", async () => {
    await renderApp("/projects/p2/deliverables")
    expect(await row("Deliverables")).toHaveTextContent("Glacier table")
    expect(headings()).toEqual([])
  })

  it("keeps a deliverable whose milestone is not in the list", async () => {
    planning.milestones = []
    await renderApp(path)
    expect(within(await screen.findByRole("list", { name: "Deliverables" })).getAllByRole("listitem")).toHaveLength(2)
  })

  it("says what a deliverable is when there is none", async () => {
    planning.deliverables = []
    await renderApp(path)
    expect(await screen.findByText(/No deliverable is declared for this project yet/)).toBeInTheDocument()
    expect(screen.getByRole("link", { name: "Declare a deliverable" })).toHaveAttribute("href", "/projects/p1/deliverables/new")
  })

  it("scrolls to the deliverable the URL names", async () => {
    const scrolled: string[] = []
    const spy = vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (this: Element) {
      scrolled.push(this.id)
    })
    await renderApp(`${path}#WL-DEL-2`)
    await row("Deliverables with no milestone")
    expect(scrolled).toContain("WL-DEL-2")
    spy.mockRestore()
  })

  it("reports the picked state, and marks it as a person's claim", async () => {
    await renderApp(path)
    const launch = await row("Deliverables with no milestone")
    await report(launch, "updated")
    expect(await screen.findByText("Reported WL-DEL-2 as updated")).toBeInTheDocument()
    expect(await within(launch).findByText("User-reported")).toBeInTheDocument()
    expect(launch).toHaveTextContent("reported 2026-10-06 10:00")
    expect(planning.deliverables.find((d) => d.id === "WL-DEL-2")?.reported_state).toBe("updated")
  })

  it("shows the server's own words beside a refused report", async () => {
    const reason = "Version 3 of the Casualty datapackage cannot be published yet: the methods sign-off by Ada Lovelace is missing. Ask her to approve version 3 first."
    server.use(http.post("/api/v1/deliverables/:id/report", () => HttpResponse.json({ error: reason }, { status: 409 })))
    await renderApp(path)
    const data = await row("Deliverables of Internal review")
    await report(data, "published")
    expect(await within(data).findByRole("alert")).toHaveTextContent(reason)
    expect(within(data).getByRole("button", { name: "Report" })).toBeEnabled()
  })
})
