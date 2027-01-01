import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent, { type UserEvent } from "@testing-library/user-event"
import { http, HttpResponse } from "msw"
import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { db } from "@/mocks/db"
import { type Investigation, enterStage, investigations } from "@/mocks/investigation"
import { server } from "@/mocks/node"
import { seedExampleProject } from "@/mocks/pages/stage"
import { actAs } from "@/mocks/people"
import { renderApp } from "@/test/render"

// ingerid leads the example project; tomas, liv, anaya, jonas and marit are its people
let project: Investigation

beforeEach(() => {
  seedExampleProject()
  project = investigations.get("pfas")!
})
afterEach(() => {
  server.events.removeAllListeners()
  localStorage.clear()
})

const [ANALYSIS, METHODOLOGY] = [1, 2]

const open = () => renderApp("/projects/pfas")

async function next(title: string | RegExp) {
  await waitFor(() => expect(within(screen.getByRole("region", { name: "What happens next" })).getByRole("heading", { level: 2 })).toHaveTextContent(title))
  return within(screen.getByRole("region", { name: "What happens next" }))
}

/** The bodies sent to one route */
function sentTo(method: string, path: RegExp) {
  const bodies: Promise<unknown>[] = []
  server.events.on("request:start", ({ request }) => {
    if (request.method === method && path.test(new URL(request.url).pathname)) bodies.push(request.clone().json())
  })
  return () => Promise.all(bodies)
}

/** Everything the current version of each deliverable needs, given */
function signEverythingOff() {
  for (const d of project.deliverables) {
    if (!d.versions.length) d.versions.push({ deliverable: d.id, n: 1, revision: "v1", ref: "Final", url: "https://docs.example.org/final", note: "", created_by: "tomas", created_at: "2026-12-01T10:00:00Z", built_on: [] })
    const at = d.versions.at(-1)!.revision!
    d.approvals = d.lanes.map((l, i) => ({
      id: 9000 + Number(d.id.at(-1)) * 10 + i, entity_kind: "deliverable", entity_id: d.id, lane: l.lane, required_role: l.role,
      review_kind: "review", state: "approved", subject_revision: at, resolving_actor: "marit", resolved_at: "2026-12-02T10:00:00Z", created_at: "2026-12-01T10:00:00Z",
    }))
  }
}

function publishEverything() {
  for (const d of project.deliverables) d.live = { version: d.versions.at(-1)!.revision!, at: "2026-12-03T10:00:00Z" }
}

const inStage = (...stages: string[]) => {
  project.history = stages.map((stage) => ({ stage, reason: "", decided_at: "2026-10-05T08:00:00Z" }))
}

async function twoSteps(user: UserEvent, within_: ReturnType<typeof within>, first: string) {
  await user.click(within_.getByRole("button", { name: first }))
  await user.click(within_.getByRole("button", { name: "Confirm" }))
}

describe("an engineering project", () => {
  it("shows no stages and never asks for them", async () => {
    const urls: string[] = []
    server.events.on("request:start", ({ request }) => {
      if (/\/(stage|deliverables.*)$/.test(new URL(request.url).pathname)) urls.push(request.url)
    })
    await renderApp("/projects/p1")
    expect((await screen.findAllByText("Draft launch copy")).length).toBeGreaterThan(0)
    expect(screen.queryByRole("list", { name: "Stages" })).not.toBeInTheDocument()
    expect(screen.queryByRole("region", { name: "What happens next" })).not.toBeInTheDocument()
    expect(urls).toEqual([])
  })
})

describe("the stage", () => {
  it("says where the project stands, what is unfinished and who can move it on", async () => {
    actAs("marit")
    await open()
    const step = await next("Finish Report")
    expect(within(screen.getByRole("list", { name: "Stages" })).getAllByRole("listitem").find((s) => s.getAttribute("aria-current") === "step")).toHaveTextContent("Report")
    expect(step.getByText("Scientific report is not finished")).toBeInTheDocument()
    expect(step.getByText(/Task PFAS-1 is still open/)).toBeInTheDocument()
    expect(await step.findByText(/Only the project lead, Ingerid Solheim, moves/)).toBeInTheDocument()
    expect(step.queryByText(/anyway/)).not.toBeInTheDocument()
  })

  it("lets the lead move on with work unfinished only with a reason", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const sent = sentTo("POST", /\/projects\/pfas\/stage$/)
    await open()
    const step = await next("Finish Report")
    await user.click(step.getByText("Move on to Story anyway"))
    const form = within(step.getByRole("form", { name: "Move on to Story" }))
    await user.click(form.getByRole("button", { name: "Move on to Story" }))
    expect(form.getByLabelText(/Why does the project move on/)).toHaveAccessibleDescription(/Write why the project moves on anyway/)
    expect(await sent()).toEqual([])
    await user.type(form.getByLabelText(/Why does the project move on/), "The report only waits for one signature.")
    await user.click(form.getByRole("button", { name: "Move on to Story" }))
    const after = await next("Finish Story")
    expect(await sent()).toEqual([{ stage: "story", notes: "The report only waits for one signature." }])
    await waitFor(() => expect(after.getByRole("heading", { level: 2 })).toHaveFocus())
    await user.click(screen.getByText("Stages so far"))
    expect(screen.getByText("The report only waits for one signature.")).toBeInTheDocument()
  })

  it("starts Research on a project that has just been created", async () => {
    const user = userEvent.setup()
    inStage()
    db.tasks = db.tasks.filter((t) => t.project !== "pfas")
    actAs("ingerid")
    await open()
    await twoSteps(user, await next("Start Research"), "Start Research")
    await next("Finish Research")
  })

  it("asks why when the lead goes back", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    await open()
    const step = await next("Finish Report")
    await user.click(step.getByText("Go back to an earlier stage"))
    const form = within(step.getByRole("form", { name: "Go back to an earlier stage" }))
    await user.click(form.getByRole("button", { name: "Go back to Research" }))
    expect(form.getByLabelText("Why does the project go back?")).toHaveAccessibleDescription(/Write why/)
    await user.type(form.getByLabelText("Why does the project go back?"), "The dataset misses a county.")
    await user.click(form.getByRole("button", { name: "Go back to Research" }))
    await next("Finish Research")
  })

  it("asks for a new reason at the next stage", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    inStage("research")
    await open()
    let step = await next("Finish Research")
    await user.click(step.getByText("Move on to Report anyway"))
    await user.type(step.getByLabelText(/Why does the project move on/), "The county answers late.")
    await user.click(step.getByRole("button", { name: "Move on to Report" }))
    step = await next("Finish Report")
    await user.click(step.getByText("Move on to Story anyway"))
    expect(step.getByLabelText(/Why does the project move on/)).toHaveValue("")
  })

  it("offers the stage before this one again after going back, and blames nobody", async () => {
    const user = userEvent.setup()
    inStage("research", "report", "story")
    actAs("ingerid")
    await open()
    const goBack = async (title: string, to: string) => {
      const step = await next(title)
      await user.click(step.getByText("Go back to an earlier stage"))
      await user.type(step.getByLabelText("Why does the project go back?"), "Something is missing.")
      await user.click(step.getByRole("button", { name: `Go back to ${to}` }))
    }
    await goBack("Finish Story", "Report")
    await goBack("Finish Report", "Research")
    const step = await next("Finish Research")
    await waitFor(() => expect(step.getByRole("heading", { level: 2 })).toHaveFocus())
    expect(step.queryByRole("alert")).not.toBeInTheDocument()
  })

  it("keeps a reason being written when somebody else moves the project meanwhile", async () => {
    const user = userEvent.setup()
    inStage("research", "report")
    actAs("ingerid")
    const { queryClient } = await open()
    const step = await next("Finish Report")
    await user.click(step.getByText("Move on to Story anyway"))
    await user.type(step.getByLabelText(/Why does the project move on/), "The county answers late.")
    await user.click(step.getByText("Go back to an earlier stage"))
    await user.type(step.getByLabelText("Why does the project go back?"), "The dataset misses a county.")
    enterStage(project, "story", "Go.")
    await act(() => queryClient.invalidateQueries())
    await next("Finish Story")
    const back = step.getByLabelText("Why does the project go back?")
    expect(back).toBeVisible()
    expect(back).toHaveValue("The dataset misses a county.")
    expect(back).toHaveFocus()
    expect(within(back.closest("form")!).getByRole("alert")).toHaveTextContent("The project moved to Story while you were writing. Check that this still holds.")
    // Writing on answers that, and the stage picked before is still picked
    await user.type(back, " Again.")
    expect(within(back.closest("form")!).queryByRole("alert")).not.toBeInTheDocument()
    await user.click(step.getByRole("button", { name: "Go back to Research" }))
    await next("Finish Research")
    expect(step.getByLabelText(/Why does the project move on/)).toHaveValue("The county answers late.")
  })

  it("says that the move was recorded when only its answer got lost", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    await open()
    const step = await next("Finish Report")
    server.use(
      http.post("/api/v1/projects/pfas/stage", () => {
        enterStage(project, "research", "The dataset misses a county.")
        return HttpResponse.error()
      }),
    )
    await user.click(step.getByText("Go back to an earlier stage"))
    await user.type(step.getByLabelText("Why does the project go back?"), "The dataset misses a county.")
    await user.click(step.getByRole("button", { name: "Go back to Research" }))
    await next("Finish Research")
    expect(screen.getByText("The connection failed for a moment, but it was saved: the project is in Research now.")).toBeInTheDocument()
    expect(screen.queryByText(/Someone else moved/)).not.toBeInTheDocument()
  })

  it("names what an earlier stage left open", async () => {
    inStage("research", "report", "story")
    actAs("marit")
    await open()
    const step = await next("Finish Story")
    const open_ = within(step.getByRole("list", { name: "Still open from an earlier stage:" }))
    expect(open_.getAllByRole("listitem").map((i) => i.textContent)).toEqual(["Reproducible analysis", "Methodology", "Scientific report"])
    // Its open tasks are named once, under what is not finished yet
    expect(open_.queryByText(/^PFAS-\d+$/)).not.toBeInTheDocument()
  })

  it("says what blocks External Distribution", async () => {
    inStage("research", "report", "story")
    actAs("ingerid")
    await open()
    const step = await next("Finish Story")
    expect(step.getByText(/Everything has to be published first. Still missing: Reproducible analysis, Methodology, Scientific report, Story \+ social/)).toBeInTheDocument()
    expect(step.queryByText(/Move on to External/)).not.toBeInTheDocument()
  })

  it("points at the Crew page when nobody leads", async () => {
    db.participants.pfas = db.participants.pfas.map((m) => ({ ...m, lead: false }))
    actAs("marit")
    await open()
    const step = await next("Finish Report")
    expect(step.getByRole("link", { name: "Add one on the Crew page" })).toHaveAttribute("href", "/projects/pfas/crew")
  })

  it("says so when someone else was faster", async () => {
    const user = userEvent.setup()
    signEverythingOff()
    db.tasks = db.tasks.filter((t) => t.project !== "pfas")
    actAs("ingerid")
    await open()
    const step = await next("Move on to Story")
    act(() => enterStage(project, "story", ""))
    await twoSteps(user, step, "Move on to Story")
    await next("Publish everything before External Distribution")
    expect(screen.getByText("Someone else moved the project to Story while you had this open.")).toBeInTheDocument()
  })
})

describe("closing", () => {
  it("asks what happens to open tasks, then leaves a project that cannot change", async () => {
    const user = userEvent.setup()
    signEverythingOff()
    publishEverything()
    inStage("research", "report", "story", "distribution")
    actAs("ingerid")
    await open()
    const step = await next("Everything is published: close the project")
    await user.click(step.getByRole("button", { name: "Close this project for good" }))
    expect(step.getByLabelText("What happens to the unfinished work?")).toHaveAccessibleDescription(/Write what happens/)
    await user.type(step.getByLabelText("What happens to the unfinished work?"), "Dropped: the last three never answered.")
    await user.click(step.getByRole("button", { name: "Close this project for good" }))
    const closed = await next("Nothing: this project is closed")
    await waitFor(() => expect(closed.getByRole("heading", { level: 2 })).toHaveFocus())
    expect(closed.getByText(/Ingerid Solheim closed it/)).toBeInTheDocument()
    expect(screen.queryByText(/Go back/)).not.toBeInTheDocument()
  })

  it("asks twice when nothing is left open", async () => {
    const user = userEvent.setup()
    signEverythingOff()
    publishEverything()
    db.tasks = db.tasks.filter((t) => t.project !== "pfas")
    inStage("research", "report", "story", "distribution")
    actAs("ingerid")
    await open()
    await twoSteps(user, await next("Everything is published: close the project"), "Close the project")
    await next("Nothing: this project is closed")
  })

  it("closes with a question about a sign-off open once the lead says why", async () => {
    const user = userEvent.setup()
    signEverythingOff()
    publishEverything()
    db.tasks = db.tasks.filter((t) => t.project !== "pfas")
    inStage("research", "report", "story", "distribution")
    const [analysis, methodology] = [project.deliverables[ANALYSIS], project.deliverables[METHODOLOGY]]
    methodology.approvals.push({
      id: 9901, entity_kind: "deliverable", entity_id: methodology.id, review_kind: "impact", state: "awaiting", lane: "",
      subject_revision: `${methodology.versions.at(-1)!.revision}+${analysis.id}@v9`, created_at: "2026-12-04T10:00:00Z",
    })
    actAs("ingerid")
    const sent = sentTo("POST", /\/close$/)
    await open()
    const step = await next("Everything is published: close the project")
    expect(step.getByText(/^Methodology has an open question: do its sign-offs still hold now that Reproducible analysis has a new version/)).toBeInTheDocument()
    const why = step.getByLabelText("What happens to the unfinished work?")
    expect(why).toHaveAccessibleDescription("Nobody can answer an open question once the project is closed. Say why it may stay open, or have it answered first.")
    await user.click(step.getByRole("button", { name: "Close this project for good" }))
    expect(why).toHaveAccessibleDescription(/Write what happens/)
    await user.type(why, "The change is a typing error.")
    await user.click(step.getByRole("button", { name: "Close this project for good" }))
    await next("Nothing: this project is closed")
    expect(await sent()).toEqual([{ notes: "The change is a typing error." }])
  })

  it("names what the note is for when tasks and questions are open", async () => {
    signEverythingOff()
    publishEverything()
    inStage("research", "report", "story", "distribution")
    const methodology = project.deliverables[METHODOLOGY]
    methodology.approvals.push({
      id: 9901, entity_kind: "deliverable", entity_id: methodology.id, review_kind: "impact", state: "awaiting", lane: "",
      subject_revision: `v1+${project.deliverables[ANALYSIS].id}@v9`, created_at: "2026-12-04T10:00:00Z",
    })
    actAs("ingerid")
    await open()
    const why = (await next("Everything is published: close the project")).getByLabelText("What happens to the unfinished work?")
    expect(why).toHaveAccessibleDescription(/^Closing does not finish these tasks\. .* Nobody can answer an open question once/)
  })
})
