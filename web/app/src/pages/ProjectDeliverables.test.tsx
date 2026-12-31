import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { HttpResponse, http } from "msw"
import { beforeEach, describe, expect, it, vi } from "vitest"
import { db } from "@/mocks/db"
import { type Investigation, investigations, submitVersion } from "@/mocks/investigation"
import { server } from "@/mocks/node"
import { planning } from "@/mocks/pages/planning"
import { seedExampleProject } from "@/mocks/pages/stage"
import { actAs } from "@/mocks/people"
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

/** An investigation: its deliverables go through versions and sign-offs */
describe("the deliverables of an investigation", () => {
  let project: Investigation
  beforeEach(() => {
    seedExampleProject()
    project = investigations.get("pfas")!
  })

  /** The example project has no milestone of its own */
  function withMilestone() {
    const child = { id: "PFAS-DEL-9", project: "pfas", name: "Map" }
    const milestones = [{ id: "PFAS-M1", title: "Launch", children: { tasks: [], deliverables: [child] } }]
    server.use(http.get("/api/v1/projects/pfas/milestones", () => HttpResponse.json({ milestones, report_states: ["published"] })))
  }

  const standingOf = async (name: string) => {
    const link = await screen.findByRole("link", { name: `See versions and sign-offs of ${name}` })
    return { link, row: link.closest("li")! }
  }

  it("say under each name which version there is, its sign-offs and what keeps it from being published", async () => {
    await renderApp("/projects/pfas/deliverables")
    const report = await standingOf("Scientific report")
    expect(report.row).toHaveTextContent(/Version 1\s*Waiting for sign-off\s*Waiting for the domain experts to sign off\./)
    expect(report.row).not.toHaveTextContent("signoff/")
    expect(report.link).toHaveAttribute("href", `/projects/pfas#deliverable-${project.deliverables[3].id}`)
    const story = await standingOf("Story + social")
    expect(story.row).toHaveTextContent(/Opens in Story\s*No version has been submitted yet\./)
  })

  it.each(["deliverables", "milestones"])("offer nothing to do on the %s page once the project is closed", async (page) => {
    actAs("ingerid")
    withMilestone()
    const { queryClient } = await renderApp(`/projects/pfas/${page}`)
    expect((await screen.findAllByRole("button", { name: "Report" })).length).toBeGreaterThan(0)
    project.closed = { at: "2026-12-04T10:00:00Z", by: "ingerid" }
    await act(() => queryClient.invalidateQueries())
    await waitFor(() => expect(screen.queryByRole("button", { name: "Report" })).not.toBeInTheDocument())
    expect(screen.queryByRole("link", { name: "Declare a deliverable" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "Add" })).not.toBeInTheDocument()
    expect(screen.getByText("This project is closed, so nothing here can change any more.")).toBeInTheDocument()
  })

  it("keep what was written about one more sign-off when the project is closed meanwhile", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const { queryClient } = await renderApp("/projects/pfas/deliverables")
    await user.click(await screen.findByText("Add a sign-off", { selector: "summary" }))
    await user.type(within(screen.getByRole("form", { name: "Add a sign-off" })).getByLabelText("Name"), "Legal, for the names in table 3")
    project.closed = { at: "2026-12-04T10:00:00Z", by: "ingerid" }
    await act(() => queryClient.invalidateQueries())
    expect(await screen.findByRole("region", { name: "What you wrote under “Add a sign-off”" })).toHaveTextContent("Legal, for the names in table 3")
    expect(screen.queryByRole("form", { name: "Add a sign-off" })).not.toBeInTheDocument()
  })

  it.each(["deliverables", "milestones"])("offer nothing to do on the %s page to people outside the Crew, and say whom to ask", async (page) => {
    actAs("actor-1") // Sam Vik, on no Crew
    withMilestone()
    await renderApp(`/projects/pfas/${page}`)
    expect(await screen.findByText(/^Only the Crew changes what this project delivers\./)).toHaveTextContent("ask Ingerid Solheim to add you")
    expect(screen.getByRole("link", { name: "See who is on the Crew" })).toHaveAttribute("href", "/projects/pfas/crew")
    expect(screen.queryByRole("button", { name: "Report" })).not.toBeInTheDocument()
    expect(screen.queryByRole("link", { name: "Declare a deliverable" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "Add" })).not.toBeInTheDocument()
  })

  it.each(["ingerid", "an administrator"])("offer every act to %s", async (who) => {
    actAs(who === "ingerid" ? who : "actor-1")
    db.me.admin = who !== "ingerid"
    withMilestone()
    await renderApp("/projects/pfas/milestones")
    expect(await screen.findByRole("button", { name: "Report" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "Add" })).toBeInTheDocument()
    expect(screen.queryByText(/^Only the Crew/)).not.toBeInTheDocument()
  })

  it("say on the form for a new one why the reader cannot declare it", async () => {
    actAs("actor-1")
    await renderApp("/projects/pfas/deliverables/new")
    expect(await screen.findByText(/^Only the Crew changes what this project delivers\./)).toBeInTheDocument()
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument()
  })

  it("report the version the row shows, and show the newer one when that is refused", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const sent: unknown[] = []
    server.events.on("request:start", ({ request }) => {
      if (request.url.endsWith("/report")) void request.clone().json().then((body) => sent.push(body))
    })
    const dataset = project.deliverables[0]
    for (const a of dataset.approvals) Object.assign(a, { state: "approved", resolving_actor: "anaya" })
    const shown = dataset.versions.at(-1)!.revision!
    const n = Number(shown.slice(1))
    await renderApp("/projects/pfas/deliverables")
    const { row: item } = await standingOf(dataset.name)
    await user.click(within(item).getByRole("button", { name: "Report" }))
    submitVersion(project, dataset, { ref: "2026-13", url: "https://example.org/13", note: "" })
    await user.click(within(within(item).getByRole("group", { name: `Report version ${n} of ${dataset.id} as published` })).getByRole("button", { name: "Confirm" }))
    expect(await within(item).findByRole("alert")).toHaveTextContent(`${shown} is not the current version`)
    await waitFor(() => expect(item).toHaveTextContent(`Version ${n + 1}`))
    // The refresh to the newer version leaves the reason and the focus where they are
    expect(within(item).getByRole("alert")).toHaveTextContent(`${shown} is not the current version`)
    await waitFor(() => expect(within(item).getByRole("button", { name: "Report" })).toHaveFocus())
    // The next question is about the version now on the page
    await user.click(within(item).getByRole("button", { name: "Report" }))
    expect(within(item).getByRole("group", { name: `Report version ${n + 1} of ${dataset.id} as published` })).toBeInTheDocument()
    expect(sent).toEqual([{ state: "published", note: "", version: shown }])
    expect(dataset.live?.version).not.toBe(`v${n + 1}`)
    server.events.removeAllListeners()
  })

  it("give no reason for one that is published", async () => {
    const dataset = project.deliverables[0]
    for (const a of dataset.approvals) Object.assign(a, { state: "approved", resolving_actor: "anaya" })
    dataset.live = { version: dataset.versions.at(-1)!.revision!, at: "2026-10-12T09:00:00Z" }
    await renderApp("/projects/pfas/deliverables")
    const { row: item } = await standingOf(dataset.name)
    expect(item).toHaveTextContent(/Published\s*See versions/)
  })

  it("say so when the versions cannot be read, and still list them", async () => {
    server.use(http.get("/api/v1/projects/:id/stage", () => HttpResponse.json({ error: "internal error" }, { status: 500 })))
    await renderApp("/projects/pfas/deliverables")
    expect(await screen.findByText("The versions and sign-offs could not be read. Reload the page to see them.")).toBeInTheDocument()
    expect(await screen.findByText("Scientific report")).toBeInTheDocument()
  })

  it("leave a project without stages as it was", async () => {
    await renderApp(path)
    await row("Deliverables of Internal review")
    expect(screen.queryByRole("link", { name: /versions and sign-offs/ })).not.toBeInTheDocument()
  })
})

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
