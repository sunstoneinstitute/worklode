import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent, { type UserEvent } from "@testing-library/user-event"
import { getResponse, http, HttpResponse } from "msw"
import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { decisionSha, shaOf } from "@/mocks/as-read"
import { handlers } from "@/mocks/all"
import { db } from "@/mocks/db"
import { type Investigation, decideVersion, enterStage, investigations, newApproval, submitVersion } from "@/mocks/investigation"
import { server } from "@/mocks/node"
import { seedExampleProject } from "@/mocks/pages/stage"
import { actAs } from "@/mocks/people"
import { withdraw } from "@/mocks/signoffsbyhand"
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

const [DATASET, ANALYSIS, METHODOLOGY, REPORT] = [0, 1, 2, 3]
const HASH = "a94a8fe5ccb19ba61c4c0873d391e987982fbbd3"
const LINK = "https://docs.example.org/next"

const open = () => renderApp("/projects/pfas")

async function next(title: string | RegExp) {
  await waitFor(() => expect(within(screen.getByRole("region", { name: "What happens next" })).getByRole("heading", { level: 2 })).toHaveTextContent(title))
  return within(screen.getByRole("region", { name: "What happens next" }))
}

/** One deliverable's card, once its version has loaded */
async function card(name: string) {
  const heading = await screen.findByRole("heading", { level: 3, name })
  const item = within(heading.closest("li")!)
  await waitFor(() => expect(item.queryByText(/^(Version \d+$|Once there is a version|Someone on the Crew|The first version can come in)/)).toBeInTheDocument())
  return item
}

/** The bodies sent to one route */
function sentTo(method: string, path: RegExp) {
  const bodies: Promise<unknown>[] = []
  server.events.on("request:start", ({ request }) => {
    if (request.method === method && path.test(new URL(request.url).pathname)) bodies.push(request.clone().json())
  })
  return () => Promise.all(bodies)
}

/** The open question about the methodology, and the note its owner wrote on it */
function explained(note = "Only the count in section 2 moves.") {
  const question = project.deliverables[METHODOLOGY].approvals.find((a) => a.review_kind === "impact")!
  question.note = note
  return question
}

/** Holds back one route's answers until `release` is called */
function holdBack(path: string) {
  let release = () => {}
  const released = new Promise<void>((resolve) => (release = resolve))
  server.use(http.get(path, async () => void (await released)))
  return () => act(async () => release())
}

/** Someone else submits a version while the reader has the page open */
function submitAs(actor: string, deliverable: number, ref: string, note = "", url = LINK) {
  const reader = db.me.id!
  actAs(actor)
  submitVersion(project, project.deliverables[deliverable], { ref, url, note })
  actAs(reader)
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

/** One deliverable's flow sign-offs on its current version, given or not */
function signOffsOf(deliverable: number, state: "approved" | "awaiting") {
  for (const a of project.deliverables[deliverable].approvals.filter((x) => x.review_kind !== "impact"))
    Object.assign(a, state === "approved" ? { state, resolving_actor: "marit", resolved_at: "2026-12-02T10:00:00Z" } : { state, resolving_actor: null, resolved_at: null })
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

  it("names what an earlier stage left open, and links to it", async () => {
    inStage("research", "report", "story")
    actAs("marit")
    await open()
    const step = await next("Finish Story")
    const open_ = within(step.getByRole("list", { name: "Still open from an earlier stage:" }))
    expect(open_.getAllByRole("listitem").map((i) => i.textContent)).toEqual(["Reproducible analysis", "Methodology", "Scientific report"])
    expect(open_.getByRole("link", { name: "Methodology" })).toHaveAttribute("href", "#deliverable-PFAS-DEL-3")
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
    expect(screen.queryByText(/Submit a new version|Go back|Report as published/)).not.toBeInTheDocument()
  })

  it("leaves the tasks to read, done ones too, and offers no new one", async () => {
    signEverythingOff()
    publishEverything()
    inStage("research", "report", "story", "distribution")
    db.tasks.find((t) => t.project === "pfas")!.state = "completed"
    actAs("ingerid")
    const { queryClient } = await open()
    expect(await screen.findByRole("textbox", { name: "New task title" })).toBeInTheDocument()
    project.closed = { at: "2026-12-04T10:00:00Z", by: "ingerid" }
    await act(() => queryClient.invalidateQueries())
    await next("Nothing: this project is closed")
    await waitFor(() => expect(screen.queryByRole("textbox", { name: "New task title" })).not.toBeInTheDocument())
    const row = within((await screen.findByRole("link", { name: "PFAS-1" })).closest("tr")!)
    await waitFor(() => expect(row.getByText("Completed")).toBeInTheDocument())
    expect(row.queryByRole("button")).not.toBeInTheDocument()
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

  it("closes with a question about a sign-off open once the lead says why, and keeps it to read", async () => {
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
    const question = within((await card("Methodology")).getByRole("region", { name: "Question about Reproducible analysis" }))
    expect(question.getByText("Nobody had answered this when the project closed.")).toBeInTheDocument()
    expect(question.queryByRole("button")).not.toBeInTheDocument()
    expect(question.queryByRole("textbox")).not.toBeInTheDocument()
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

describe("signing off a version", () => {
  it("tells the reader what waits for them and sends the version on screen", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    const sent = sentTo("POST", /\/approvals\/\d+\/decide$/)
    await open()
    const step = await next("Finish Report")
    expect(await step.findByRole("link", { name: "Sign off the scientific report" })).toHaveAttribute("href", "#deliverable-PFAS-DEL-4")
    const report = await card("Scientific report")
    const form = within(report.getByRole("form", { name: "Domain Expert sign-off of Scientific report" }))
    await user.click(form.getByRole("button", { name: "Approve version 1" }))
    expect(await report.findByText(/Jonas Berg approved it/)).toBeInTheDocument()
    expect(await sent()).toEqual([expect.objectContaining({ verdict: "approve", revision: "v1" })])
    expect(step.queryByRole("link", { name: "Sign off the scientific report" })).not.toBeInTheDocument()
    await waitFor(() => expect(report.getByRole("heading", { level: 3 })).toHaveFocus())
  })

  it("needs a reason to ask for changes", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    const sent = sentTo("POST", /\/approvals\/\d+\/decide$/)
    await open()
    const report = await card("Scientific report")
    const form = within(report.getByRole("form", { name: "Domain Expert sign-off of Scientific report" }))
    await user.click(form.getByRole("button", { name: "Ask for changes" }))
    expect(form.getByRole("textbox")).toBeInvalid()
    expect(await sent()).toEqual([])
    await user.type(form.getByRole("textbox"), "Table 2 mixes two units.")
    await user.click(form.getByRole("button", { name: "Ask for changes" }))
    expect(await report.findByText(/Jonas Berg asked for changes/)).toBeInTheDocument()
    expect(report.getByText("Table 2 mixes two units.")).toBeInTheDocument()
    expect(await sent()).toEqual([expect.objectContaining({ verdict: "request_changes", note: "Table 2 mixes two units." })])
  })

  it("tells people who may not decide why, and who can", async () => {
    actAs("tomas") // a journalist, but the report is his own
    await open()
    const report = await card("Scientific report")
    expect(await report.findByText("You submitted this version, so someone else has to sign it off.")).toBeInTheDocument()
    expect(report.getByText("Waiting for a Domain Expert.")).toBeInTheDocument()
    expect(report.queryByRole("button", { name: /Approve/ })).not.toBeInTheDocument()
    expect(screen.queryByText("Waiting for you")).not.toBeInTheDocument()
  })

  it("names the reviewer when the project chose one", async () => {
    const row = project.deliverables[REPORT].approvals.find((a) => a.lane === "report/expert")!
    Object.assign(row, { required_role: null, required_actor: "anaya" })
    actAs("jonas")
    await open()
    expect(await (await card("Scientific report")).findByText("Waiting for Anaya Rao.")).toBeInTheDocument()
  })

  it("shows a sign-off that somebody added by hand like the others, once", async () => {
    const report = project.deliverables[REPORT]
    const revision = report.versions.at(-1)!.revision
    const added = { id: 9901, entity_kind: "deliverable", entity_id: report.id, review_kind: "review", state: "awaiting", subject_revision: revision, created_by: "ingerid", created_at: "2026-12-01T10:00:00Z" }
    report.approvals.push({ ...added, lane: "legal", required_role: "publishers" }, { ...added, id: 9902, lane: "" })
    actAs("jonas")
    await open()
    const shown = await card("Scientific report")
    const rows = await within(shown.getByRole("list", { name: "Sign-offs of Scientific report" })).findAllByRole("listitem")
    expect(rows.map((r) => r.textContent)).toContainEqual(expect.stringMatching(/^PublisherWaitingWaiting for a Publisher\./))
    expect(rows.at(-1)).toHaveTextContent(/^ReviewerWaiting/)
    expect(shown.queryByText(/legal|added by hand|to sign off/)).not.toBeInTheDocument()
  })

  it("keeps a note being written when the sign-off is refused or asked for again meanwhile", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    const { queryClient } = await open()
    const report = await card("Scientific report")
    const field = within(report.getByRole("form", { name: /Domain Expert/ })).getByRole("textbox")
    await user.type(field, "Table 2 mixes two units.")
    const row = project.deliverables[REPORT].approvals.find((a) => a.required_role === "domain-experts" && a.state === "awaiting")!
    // Another Domain Expert asks for changes, and the sign-off stays open
    Object.assign(row, { state: "changes_requested", resolving_actor: "marit", resolved_at: "2026-11-07T10:00:00Z", decision_note: "Chapter 3 is missing." })
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    expect(await report.findByText(/Marit Holt asked for changes/)).toBeInTheDocument()
    expect(field).toBeVisible()
    expect(field).toHaveValue("Table 2 mixes two units.")
    expect(field).toHaveFocus()

    Object.assign(row, { state: "awaiting", resolving_actor: null, resolved_at: null, decision_note: null })
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    await waitFor(() => expect(report.queryByText(/Marit Holt asked for changes/)).not.toBeInTheDocument())
    expect(field).toHaveValue("Table 2 mixes two units.")
    expect(field).toHaveFocus()

    // Given by somebody else, it cannot be given again: the note waits until its writer lets go of it
    Object.assign(row, { state: "approved", resolving_actor: "marit", resolved_at: "2026-11-07T11:00:00Z" })
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    expect(await report.findByText("Marit Holt gave this sign-off while you were writing.")).toBeInTheDocument()
    expect(field).toHaveValue("Table 2 mixes two units.")
    await user.click(report.getByRole("button", { name: "Discard what you wrote" }))
    expect(field).not.toBeInTheDocument()
  })

  /** A sign-off somebody asked for beside the review flow's */
  function askedOf(fields: Parameters<typeof newApproval>[0]) {
    const report = project.deliverables[REPORT]
    const row = newApproval({ entity_kind: "deliverable", entity_id: report.id, lane: "legal", subject_revision: "v1", created_by: "tomas", ...fields })
    report.approvals.push(row)
    return row
  }

  it("lets the person a sign-off was asked of give it, whatever their role, and nobody else", async () => {
    const user = userEvent.setup()
    const row = askedOf({ required_actor: "liv" })
    actAs("jonas")
    const { queryClient } = await open()
    const report = await card("Scientific report")
    expect(await report.findByText("Waiting for Liv Dahl.")).toBeInTheDocument()
    expect(report.queryByRole("form", { name: /^Reviewer sign-off/ })).not.toBeInTheDocument()
    actAs("liv")
    await act(() => queryClient.invalidateQueries())
    const form = within(await report.findByRole("form", { name: "Reviewer sign-off of Scientific report" }))
    await user.click(form.getByRole("button", { name: "Approve version 1" }))
    expect(await report.findByText(/Liv Dahl approved it/)).toBeInTheDocument()
    expect(row).toMatchObject({ state: "approved", resolving_actor: "liv" })
  })

  it("asks for a sign-off added by hand again on the next version, given or not", async () => {
    askedOf({ required_actor: "liv" })
    askedOf({ lane: "method", required_role: "data-scientists", state: "approved", resolving_actor: "liv", resolved_at: "2026-11-07T10:00:00Z" })
    submitAs("ingerid", REPORT, "Draft 2")
    actAs("tomas")
    await open()
    const report = await card("Scientific report")
    expect(await report.findByText("Waiting for Liv Dahl.")).toBeInTheDocument()
    expect(report.getByText("Waiting for a Data Scientist.")).toBeInTheDocument()
  })

  it("empties the note once changes are asked for, and folds the form away", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    await open()
    const report = await card("Scientific report")
    const form = within(report.getByRole("form", { name: /Domain Expert/ }))
    await user.type(form.getByRole("textbox"), "Table 2 mixes two units.")
    await user.click(form.getByRole("button", { name: "Ask for changes" }))
    const again = await report.findByText("Decide again")
    const field = () => within(report.getByRole("form", { name: /Domain Expert/, hidden: true })).getByRole("textbox", { hidden: true })
    await waitFor(() => expect(field()).not.toBeVisible())
    await user.click(again)
    expect(field()).toBeVisible()
    expect(field()).toHaveValue("")
  })

  it("holds a decision when a newer version came in, until the reader has read it", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    await open()
    const report = await card("Scientific report")
    await user.type(within(report.getByRole("form", { name: /Domain Expert/ })).getByRole("textbox"), "Read all of it.")
    act(() => {
      actAs("tomas")
      submitVersion(project, project.deliverables[REPORT], { ref: "Draft 2", url: LINK, note: "New chapter 3." })
      actAs("jonas")
    })
    const sent = sentTo("POST", /\/approvals\/\d+\/decide$/)
    // The server refuses the old version, and the page then shows the new one
    await user.click(report.getByRole("button", { name: "Approve version 1" }))
    expect(await report.findByText(/Version 2 came in while you had this open/)).toBeInTheDocument()
    expect(await sent()).toEqual([expect.objectContaining({ revision: "v1" })])
    expect(report.getByText("New chapter 3.")).toBeInTheDocument()
    await user.click(report.getByRole("button", { name: "Approve version 2" }))
    expect(await sent()).toHaveLength(1)
    expect(within(report.getByRole("form", { name: /Domain Expert/ })).getByRole("textbox")).toHaveValue("Read all of it.")
    await user.click(report.getByRole("button", { name: "I have read version 2" }))
    await user.click(report.getByRole("button", { name: "Approve version 2" }))
    expect(await report.findByText(/Jonas Berg approved it/)).toBeInTheDocument()
    expect((await sent()).at(-1)).toEqual(expect.objectContaining({ revision: "v2" }))
  })

  it("holds a decision until the version it is about is on screen", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    const { queryClient } = await open()
    const report = await card("Scientific report")
    await user.type(within(report.getByRole("form", { name: /Domain Expert/ })).getByRole("textbox"), "Read all of it.")
    submitAs("tomas", REPORT, "Draft 2", "New chapter 3.", "https://docs.example.org/pfas-report-2")
    const release = holdBack("/api/v1/deliverables/PFAS-DEL-4/versions")
    // Only the stage is read again, as when the reader comes back to the window
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    expect(await report.findByRole("button", { name: "Approve version 2" })).toBeDisabled()
    expect(report.getByText("Version 2 is loading. You can decide once it is on screen.")).toBeInTheDocument()
    expect(report.queryByRole("button", { name: "I have read version 2" })).not.toBeInTheDocument()
    await release()
    await user.click(await report.findByRole("button", { name: "I have read version 2" }))
    await waitFor(() => expect(report.getByRole("heading", { level: 3 })).toHaveFocus())
    expect(report.getByRole("link", { name: /Open it/ })).toHaveAttribute("href", "https://docs.example.org/pfas-report-2")
    expect(report.getByRole("button", { name: "Approve version 2" })).toBeEnabled()
    expect(within(report.getByRole("form", { name: /Domain Expert/ })).getByRole("textbox")).toHaveValue("Read all of it.")
  })

  /** Another domain expert decides on the report while the reader has the page open */
  function decideReport(state: string, decision_note = "") {
    return Object.assign(project.deliverables[REPORT].approvals.find((a) => a.lane === "report/expert")!, {
      state, decision_note, resolving_actor: "anaya", resolved_at: "2026-12-04T10:00:00Z",
    })
  }

  it("records nothing over a decision its reader has not seen, says whose it is and why, and lets them decide again", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    const sent = sentTo("POST", /\/approvals\/\d+\/decide$/)
    await open()
    const report = await card("Scientific report")
    const form = within(report.getByRole("form", { name: /Domain Expert/ }))
    await user.type(form.getByRole("textbox"), "Read all of it.")
    const undecided = decisionSha(project.deliverables[REPORT].approvals.find((a) => a.lane === "report/expert")!)
    const theirs = decideReport("changes_requested", "Cite the source.")
    const decided = decisionSha(theirs)
    await user.click(form.getByRole("button", { name: "Approve version 1" }))
    expect(await form.findByText(/^Nothing was recorded, because Anaya Rao asked for changes to Scientific report after you read it: “Cite the source\.”/)).toBeInTheDocument()
    expect(theirs).toMatchObject({ state: "changes_requested", resolving_actor: "anaya" })
    expect(report.getByText("Cite the source.", { selector: "blockquote" })).toBeInTheDocument()
    expect(report.getByText("Anaya Rao decided while you had this open. Read what they say before you decide.")).toBeInTheDocument()
    expect(form.getByRole("button", { name: "Approve version 1" })).toBeDisabled()
    expect(form.getByRole("textbox")).toHaveValue("Read all of it.")

    await user.click(report.getByRole("button", { name: "I have read it" }))
    expect(report.getByText("Domain Expert", { selector: "span" }).closest("p")).toHaveFocus()
    await user.click(form.getByRole("button", { name: "Approve version 1" }))
    expect(await report.findByText(/Jonas Berg approved it/)).toBeInTheDocument()
    expect(await sent()).toMatchObject([{ decision_sha256: undecided }, { decision_sha256: decided }])
  })

  it("holds a decision when somebody else's came in by itself, until the reader has read it", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    const { queryClient } = await open()
    const report = await card("Scientific report")
    decideReport("changes_requested", "Cite the source.")
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    // The form stands folded away under a sign-off that has a decision
    await user.click(await report.findByText("Decide again"))
    const form = within(report.getByRole("form", { name: /Domain Expert/ }))
    expect(form.getByRole("button", { name: "Approve version 1" })).toBeDisabled()
    expect(form.getByRole("button", { name: "Ask for changes" })).toBeDisabled()
    expect(form.getByText("Read what Anaya Rao decided first, then decide.")).toBeInTheDocument()
    await user.click(report.getByRole("button", { name: "I have read it" }))
    expect(form.getByRole("button", { name: "Approve version 1" })).toBeEnabled()
  })

  /** While the reader has the page open, another domain expert signs the methodology off, and the Science Lead says that this no longer holds */
  function openAgain() {
    const methodology = project.deliverables[METHODOLOGY]
    const row = methodology.approvals.find((a) => a.lane === "methodology/domain-expert")!
    Object.assign(row, { state: "approved", resolving_actor: "marit", resolved_at: "2026-12-04T10:00:00Z" })
    const question = explained()
    actAs("anaya")
    decideVersion(project, methodology, question, {
      verdict: "request_changes", note: "Look at table 2.", revision: question.subject_revision, note_sha256: shaOf(question.note), decision_sha256: decisionSha(question),
    })
    actAs("jonas")
  }
  /** The domain experts' sign-off of the methodology, not given yet */
  function undecided() {
    const row = project.deliverables[METHODOLOGY].approvals.find((a) => a.lane === "methodology/domain-expert")!
    Object.assign(row, { state: "awaiting", resolving_actor: null, resolved_at: null })
    actAs("jonas")
  }

  it("says why a sign-off is asked for again when it was given and taken back meanwhile", async () => {
    const user = userEvent.setup()
    undecided()
    await open()
    const methodology = await card("Methodology")
    const form = within(methodology.getByRole("form", { name: "Domain Expert sign-off of Methodology" }))
    await user.type(form.getByRole("textbox"), "Read all of it.")
    openAgain()
    await user.click(form.getByRole("button", { name: "Approve version 1" }))
    expect(await form.findByText(/^Nothing was recorded, because Anaya Rao said after you read it that the approval of Methodology no longer holds, so it is asked for again: “Look at table 2\.”/)).toBeInTheDocument()
    expect(methodology.getByText("Anaya Rao said while you had this open that the approval of this version no longer holds. Read why before you decide.")).toBeInTheDocument()
    expect(form.getByRole("button", { name: "Approve version 1" })).toBeDisabled()
    expect(form.getByRole("textbox")).toHaveValue("Read all of it.")
    await user.click(methodology.getByRole("button", { name: "I have read it" }))
    await user.click(form.getByRole("button", { name: "Approve version 1" }))
    expect(await methodology.findByText(/Jonas Berg approved it/)).toBeInTheDocument()
  })

  it("holds a decision on a sign-off that opened again by itself, until the reader has read why", async () => {
    const user = userEvent.setup()
    undecided()
    const { queryClient } = await open()
    const methodology = await card("Methodology")
    openAgain()
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    const approve = () => methodology.getByRole("button", { name: "Approve version 1" })
    await waitFor(() => expect(approve()).toBeDisabled())
    expect(methodology.getByText("Read what Anaya Rao said first, then decide.")).toBeInTheDocument()
    expect(methodology.getByText("Look at table 2.", { selector: "blockquote" })).toBeInTheDocument()
    await user.click(methodology.getByRole("button", { name: "I have read it" }))
    expect(approve()).toBeEnabled()
  })

  it("keeps the reason and the words when the sign-off was withdrawn meanwhile", async () => {
    const user = userEvent.setup()
    const report = project.deliverables[REPORT]
    const legal = newApproval({ entity_kind: "deliverable", entity_id: report.id, lane: "legal", required_role: "domain-experts", subject_revision: "v1", created_by: "tomas" })
    report.approvals.push(legal)
    actAs("jonas")
    await open()
    const shown = await card("Scientific report")
    const row = within(within(shown.getByRole("list", { name: "Sign-offs of Scientific report" })).getAllByRole("listitem").at(-1)!)
    await user.type(row.getByRole("textbox"), "Read all of it.")
    actAs("tomas")
    withdraw(report, legal, "The lawyer read it.")
    actAs("jonas")
    await user.click(row.getByRole("button", { name: "Approve version 1" }))
    const says = /^Nothing was recorded, because Tomas Lind withdrew this sign-off of Scientific report after you read it: “The lawyer read it\.”/
    expect(within(await shown.findByRole("region", { name: /^What you wrote under/ })).getByText("Read all of it.")).toBeInTheDocument()
    expect(shown.getByText(says)).toBeInTheDocument()
    expect(within(shown.getByRole("list", { name: "Sign-offs of Scientific report" })).queryAllByRole("listitem")).toHaveLength(3)
  })

  it("asks nobody to read a decision of their own, or one they cannot answer", async () => {
    actAs("marit")
    const { queryClient } = await open()
    const report = await card("Scientific report")
    decideReport("changes_requested", "Cite the source.")
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    expect(await report.findByText(/Anaya Rao asked for changes/)).toBeInTheDocument()
    expect(report.queryByText(/while you had this open/)).not.toBeInTheDocument()
  })

  it("keeps who gave a sign-off first, and the words written for it", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    await open()
    const report = await card("Scientific report")
    await user.type(within(report.getByRole("form", { name: /Domain Expert/ })).getByRole("textbox"), "Table 2 mixes two units.")
    const theirs = decideReport("approved")
    await user.click(report.getByRole("button", { name: "Ask for changes" }))
    expect(await report.findByText(/^Nothing was recorded, because Anaya Rao approved Scientific report after you read it\./)).toBeInTheDocument()
    expect(theirs.state).toBe("approved")
    expect(report.getByText(/Anaya Rao approved it/)).toBeInTheDocument()
    expect(report.getByDisplayValue("Table 2 mixes two units.")).toBeInTheDocument()
  })

  it("counts as given when only the answer got lost, at once or once the page can be read again", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    const { queryClient } = await open()
    const report = await card("Scientific report")
    const lost = http.all("/api/v1/*", () => HttpResponse.error())
    server.use(
      http.post("/api/v1/approvals/:id/decide", async ({ request }) => {
        await getResponse(handlers, request)
        server.use(lost)
        return HttpResponse.error()
      }),
    )
    await user.click(report.getByRole("button", { name: "Approve version 1" }))
    expect(await report.findByText(/it is not known whether this was recorded/)).toBeInTheDocument()
    server.resetHandlers()
    await act(() => queryClient.refetchQueries({ queryKey: ["projects", "stage"] }))
    expect(await report.findByText(/Jonas Berg approved it/)).toBeInTheDocument()
    await waitFor(() => expect(report.queryByText(/it is not known whether/)).not.toBeInTheDocument())
    expect(report.queryByRole("region", { name: /^What you wrote/ })).not.toBeInTheDocument()
  })

  it("takes no decision on a version that could not be read", async () => {
    actAs("jonas")
    server.use(http.get("/api/v1/deliverables/PFAS-DEL-4/versions", () => HttpResponse.json({ error: "internal error" }, { status: 500 })))
    await open()
    const report = await card("Scientific report")
    expect(await report.findByText("You can decide once version 1 has been read.")).toBeInTheDocument()
    expect(report.getByRole("button", { name: "Approve version 1" })).toBeDisabled()
  })
})

describe("a change to what a deliverable is built on", () => {
  it("asks a prior approver in plain words, and yes keeps every sign-off", async () => {
    const user = userEvent.setup()
    explained()
    actAs("jonas")
    const sent = sentTo("POST", /\/approvals\/\d+\/decide$/)
    await open()
    const step = await next("Finish Report")
    expect(await step.findByRole("link", { name: "Say whether the approval of the methodology still holds" })).toBeInTheDocument()
    const methodology = await card("Methodology")
    const question = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    expect(question.getByRole("heading", { name: "Reproducible analysis changed after you approved this methodology. Does your approval still hold?" })).toBeInTheDocument()
    expect(await question.findByText(/The number over the limit goes from 12 to 13/)).toBeInTheDocument()
    await user.click(question.getByRole("button", { name: "Yes, it still holds" }))
    expect(await methodology.findByText("Ready to publish")).toBeInTheDocument()
    await waitFor(() => expect(methodology.getByRole("heading", { level: 3 })).toHaveFocus())
    expect(await sent()).toEqual([expect.objectContaining({ verdict: "approve", revision: "v1+PFAS-DEL-2@v2" })])
    expect(methodology.getByText(/Jonas Berg approved it/)).toBeInTheDocument()
  })

  it("opens every sign-off again on a no with its reason", async () => {
    const user = userEvent.setup()
    explained()
    actAs("anaya")
    await open()
    const methodology = await card("Methodology")
    const question = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    await user.click(question.getByRole("button", { name: "No, look at it again" }))
    expect(question.getByRole("textbox", { name: "Note" })).toBeInvalid()
    await user.type(question.getByRole("textbox", { name: "Note" }), "The limits section quotes the old number.")
    await user.click(question.getByRole("button", { name: "No, look at it again" }))
    await waitFor(() => expect(methodology.queryByRole("region", { name: "Question about Reproducible analysis" })).not.toBeInTheDocument())
    expect(methodology.getByText("Jonas Berg had approved it. Waiting for a Domain Expert.")).toBeInTheDocument()
    expect(methodology.getByText("You had approved it. Waiting for you.")).toBeInTheDocument()
    expect(methodology.getAllByText("Opened again")).toHaveLength(2)
    expect(methodology.getByRole("button", { name: "Approve version 1" })).toBeInTheDocument()
    // What changed, in which version, by whom, and who said that it matters
    const why = within(methodology.getByRole("region", { name: "Why sign-offs of Methodology opened again" }))
    expect(why.getByRole("heading", { name: "Opened again because the reproducible analysis changed" })).toBeInTheDocument()
    expect(why.getByText(/^Ingerid Solheim submitted version 2 of the reproducible analysis, /)).toBeInTheDocument()
    expect(why.getByText(/The number over the limit goes from 12 to 13/)).toBeInTheDocument()
    expect(why.getByText(/^You looked at the change and said that the approvals no longer hold, /)).toBeInTheDocument()
    expect(why.getByText("The limits section quotes the old number.")).toBeInTheDocument()

    // Given again, a sign-off has nothing left to explain
    await user.click(methodology.getByRole("button", { name: "Approve version 1" }))
    expect(await methodology.findByText(/^You approved it|^Anaya Rao approved it/)).toBeInTheDocument()
    expect(methodology.getAllByText("Opened again")).toHaveLength(1)
  })

  it("says who changed what beside the question itself", async () => {
    actAs("jonas")
    await open()
    const question = within((await card("Methodology")).getByRole("region", { name: "Question about Reproducible analysis" }))
    expect(await question.findByText(/^Ingerid Solheim submitted version 2 of the reproducible analysis, .*; this was built on version 1\./)).toBeInTheDocument()
    expect(question.getByText(/Corrects the unit for two waterworks/)).toBeInTheDocument()
    const link = await question.findByRole("link", { name: /Open the change/ })
    expect(link).toHaveAttribute("href", expect.stringContaining("9fceb02d0ae598e95dc970b74767f19372d61af8"))
    // Never over the page somebody is writing on
    expect(link).toHaveAttribute("target", "_blank")
    expect(link).toHaveAttribute("rel", "noreferrer")
  })

  it("asks whoever submitted the version to say what the change means, before anyone answers", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    await open()
    const step = await next("Finish Report")
    expect(await step.findByRole("link", { name: "Say what a change means for the methodology" })).toHaveAttribute("href", "#deliverable-PFAS-DEL-3")
    const methodology = await card("Methodology")
    const question = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    expect(question.getByRole("heading", { name: /Reproducible analysis changed after Anaya Rao and Jonas Berg approved this/ })).toBeInTheDocument()
    expect(question.queryByRole("button", { name: /still holds/ })).not.toBeInTheDocument()
    await user.click(question.getByRole("button", { name: "Save the explanation" }))
    expect(question.getByLabelText(/^What does the change mean here/)).toBeInvalid()
    await user.type(question.getByLabelText(/^What does the change mean here/), "Only the count in section 2 moves.")
    await user.click(question.getByRole("button", { name: "Save the explanation" }))
    expect(await question.findByText("What it means here")).toBeInTheDocument()
    await waitFor(() => expect(methodology.getByRole("heading", { level: 3 })).toHaveFocus())
    expect(question.getByText("Waiting for Anaya Rao and Jonas Berg to answer.")).toBeInTheDocument()
    // It can still be corrected, but is no longer what everyone waits for
    expect(question.getByText("Change the explanation")).toBeInTheDocument()
    expect(step.queryByRole("link", { name: /Say what a change means/ })).not.toBeInTheDocument()
  })

  it("keeps the words of an explanation when its question is gone", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const { queryClient } = await open()
    const methodology = await card("Methodology")
    const box = methodology.getByRole("textbox", { name: /^What does the change mean here/ })
    await user.type(box, "Only the count in section 2 moves.")
    // A new version of the methodology is built on the change, so nobody has to ask any more
    submitAs("liv", METHODOLOGY, "Methodology, 9 November")
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    const kept = within(await methodology.findByRole("region", { name: "What you wrote under “What the change means here”" }))
    expect(box).not.toBeInTheDocument()
    expect(kept.getByText("Only the count in section 2 moves.")).toBeInTheDocument()
    await user.click(kept.getByRole("button", { name: "Discard it" }))
    await waitFor(() => expect(methodology.getByRole("heading", { level: 3 })).toHaveFocus())
  })

  it("keeps an explanation being written when somebody else's appears, or theirs is taken away", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const { queryClient } = await open()
    const methodology = await card("Methodology")
    const question = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    const box = question.getByRole("textbox", { name: /^What does the change mean here/ })
    await user.type(box, "Only the count")
    explained("Nothing changes here.")
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    expect(await question.findByText("Nothing changes here.")).toBeInTheDocument()
    expect(box).toBeVisible()
    expect(box).toHaveValue("Only the count")
    expect(box).toHaveFocus()

    // A newer version takes their note away: what was typed here stays, and is about the older one
    submitAs("ingerid", ANALYSIS, HASH, "Leaves out two counties.", `https://github.com/sunstoneinstitute/pfas-no-analysis/commit/${HASH}`)
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects"] }))
    expect(await question.findByRole("alert")).toHaveTextContent("Read what changed before you explain it.")
    expect(question.queryByText("Nothing changes here.")).not.toBeInTheDocument()
    expect(box).toBeVisible()
    expect(box).toHaveValue("Only the count")
    await user.click(question.getByRole("button", { name: "I have read what changed" }))
    await user.click(question.getByRole("button", { name: "Save the explanation" }))
    expect(await question.findByText("What it means here")).toBeInTheDocument()
    // Written down, the form folds away until somebody corrects it
    await waitFor(() => expect(box).not.toBeVisible())
    await user.click(question.getByRole("button", { name: "Change the explanation" }))
    expect(box).toBeVisible()
    expect(box).toHaveValue("Only the count")
  })

  it("does not replace an explanation unseen when somebody else wrote or changed it, and shows both", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const { queryClient } = await open()
    const question = within((await card("Methodology")).getByRole("region", { name: "Question about Reproducible analysis" }))
    const box = question.getByRole("textbox", { name: /^What does the change mean here/ })
    const save = () => user.click(question.getByRole("button", { name: "Save the explanation" }))
    const overtaken = "This was changed while you were writing. The new text is above. Saving yours replaces it."
    await user.type(box, "Mine.")
    const theirs = explained("Theirs.")
    await save()
    expect(await question.findByRole("alert")).toHaveTextContent(
      "Nothing was recorded, because somebody wrote or changed this note after you read it. The page now has the newest version.",
    )
    expect(theirs.note).toBe("Theirs.")
    expect(await question.findByText("Theirs.")).toBeInTheDocument()
    expect(box).toBeVisible()
    expect(box).toHaveValue("Mine.")
    expect(question.getByText(overtaken)).toBeInTheDocument()
    await save()
    await waitFor(() => expect(box).not.toBeVisible())
    expect(theirs.note).toBe("Mine.")
    expect(question.queryByText(overtaken)).toBeNull()

    // One that comes in by itself while they correct theirs is one click away
    await user.click(question.getByRole("button", { name: "Change the explanation" }))
    await user.type(box, " And more.")
    explained("Theirs, again.")
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    expect(await question.findByText(overtaken)).toBeInTheDocument()
    expect(box).toHaveValue("Mine. And more.")
    await user.click(question.getByRole("button", { name: "Use the new text instead" }))
    expect(box).toHaveValue("Theirs, again.")
    expect(box).toHaveFocus()
    expect(question.queryByText(overtaken)).toBeNull()
  })

  it("tells an approver whom the question waits for while nobody has explained the change", async () => {
    actAs("jonas")
    await open()
    const step = await next("Finish Report")
    const question = within((await card("Methodology")).getByRole("region", { name: "Question about Reproducible analysis" }))
    expect(question.getByText("Nobody has written yet what this change means. This can be decided once Ingerid Solheim has done that.")).toBeInTheDocument()
    expect(question.queryByRole("textbox")).not.toBeInTheDocument()
    expect(question.queryByRole("button")).not.toBeInTheDocument()
    expect(step.queryByRole("link", { name: /still holds/ })).not.toBeInTheDocument()
  })

  it("offers someone who neither approved nor submitted it no form, and says who has the next word", async () => {
    actAs("marit")
    await open()
    const question = within((await card("Methodology")).getByRole("region", { name: "Question about Reproducible analysis" }))
    expect(question.getByText(/^Only Ingerid Solheim can write what this change means/)).toBeInTheDocument()
    expect(question.getByText("After that, Anaya Rao and Jonas Berg say whether it still holds.")).toBeInTheDocument()
    expect(question.queryByRole("textbox")).not.toBeInTheDocument()
  })

  it("keeps an answer that came too late, and says that it was not recorded", async () => {
    const user = userEvent.setup()
    explained()
    actAs("jonas")
    const { queryClient } = await open()
    const methodology = await card("Methodology")
    const question = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    await user.type(question.getByRole("textbox", { name: "Note" }), "Fine by me.")
    // A newer version takes the explanation away, unseen
    submitAs("ingerid", ANALYSIS, HASH, "Leaves out two counties.", `https://github.com/sunstoneinstitute/pfas-no-analysis/commit/${HASH}`)
    await user.click(question.getByRole("button", { name: "Yes, it still holds" }))
    expect(await question.findByRole("alert")).toHaveTextContent("Nothing was decided, because the version under review changed after you read it.")
    expect(await question.findByText(/^Nobody has written yet what this change means/)).toBeInTheDocument()
    expect(question.getByRole("button", { name: "Yes, it still holds" })).toBeDisabled()
    expect(question.getByRole("textbox", { name: "Note" })).toHaveValue("Fine by me.")

    explained("Table 2 loses two rows.")
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    await user.click(await question.findByRole("button", { name: "I have read what changed" }))
    await user.click(question.getByRole("button", { name: "Yes, it still holds" }))
    expect(await methodology.findByText("Ready to publish")).toBeInTheDocument()
  })

  it("takes no answer to an explanation that somebody changed, until the reader has read the new one", async () => {
    const user = userEvent.setup()
    const read = explained()
    actAs("jonas")
    const { queryClient } = await open()
    const methodology = await card("Methodology")
    const question = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    const yes = () => question.getByRole("button", { name: "Yes, it still holds" })
    const sent = sentTo("POST", /\/approvals\/\d+\/decide$/)
    await user.type(question.getByRole("textbox", { name: "Note" }), "Fine by me.")
    explained("Table 2 loses two rows.")
    await user.click(yes())
    expect(await question.findByText(/^Nothing was decided, because somebody wrote or changed the note on what this change means after you read it\./)).toBeInTheDocument()
    expect(read.state).toBe("awaiting")
    const held = async (words: string) => {
      expect(await question.findByText(words)).toBeInTheDocument()
      expect(question.getByText("Somebody changed what it means here while you had this open. Read it before you answer.")).toBeInTheDocument()
      expect(yes()).toBeDisabled()
      expect(question.getByRole("textbox", { name: "Note" })).toHaveValue("Fine by me.")
      await user.click(question.getByRole("button", { name: "I have read what changed" }))
      expect(question.getByRole("heading", { level: 4 })).toHaveFocus()
      expect(yes()).toBeEnabled()
    }
    await held("Table 2 loses two rows.")

    // One that comes in by itself holds the answer before it is sent
    explained("Table 2 loses three rows.")
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    await held("Table 2 loses three rows.")
    await user.click(yes())
    expect(await methodology.findByText("Ready to publish")).toBeInTheDocument()
    expect(await sent()).toEqual(["Only the count in section 2 moves.", "Table 2 loses three rows."].map((note) => expect.objectContaining({ note_sha256: shaOf(note) })))
  })

  it.each([
    { state: "approved", note: "", says: /^Nothing was recorded, because Anaya Rao said after you read it that the approval of Methodology still holds\./ },
    { state: "changes_requested", note: "Look at table 2.", says: /^Nothing was recorded, because Anaya Rao said after you read it that the approval of Methodology no longer holds: “Look at table 2\.”/ },
  ])("says who answered first and what, and keeps the words, when that was $state", async ({ state, note, says }) => {
    const user = userEvent.setup()
    const question = explained()
    actAs("jonas")
    const sent = sentTo("POST", /\/approvals\/\d+\/decide$/)
    await open()
    const methodology = await card("Methodology")
    const form = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    await user.type(form.getByRole("textbox", { name: "Note" }), "Fine by me.")
    const undecided = decisionSha(question)
    Object.assign(question, { state, decision_note: note, resolving_actor: "anaya", resolved_at: "2026-12-04T10:00:00Z" })
    await user.click(form.getByRole("button", { name: "Yes, it still holds" }))
    // The question is answered, so its form goes, and leaves the reason and the words
    await waitFor(() => expect(methodology.queryByRole("region", { name: "Question about Reproducible analysis" })).not.toBeInTheDocument())
    expect(methodology.getByText(says)).toBeInTheDocument()
    expect(within(methodology.getByRole("region", { name: /^What you wrote under/ })).getByText("Fine by me.")).toBeInTheDocument()
    expect(question).toMatchObject({ state, resolving_actor: "anaya" })
    expect(await sent()).toMatchObject([{ decision_sha256: undecided }])
  })

  it("keeps the reason and the words when a new version took the question away", async () => {
    const user = userEvent.setup()
    explained()
    actAs("jonas")
    await open()
    const methodology = await card("Methodology")
    const form = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    await user.type(form.getByRole("textbox", { name: "Note" }), "Fine by me.")
    submitAs("liv", METHODOLOGY, "Methodology, 9 November")
    await user.click(form.getByRole("button", { name: "Yes, it still holds" }))
    expect(within(await methodology.findByRole("region", { name: /^What you wrote under/ })).getByText("Fine by me.")).toBeInTheDocument()
    expect(methodology.getByText(/^Nothing was recorded, because there is a new version of Methodology, so nobody has to answer this question any more\./)).toBeInTheDocument()
    expect(methodology.queryByRole("region", { name: "Question about Reproducible analysis" })).not.toBeInTheDocument()
  })

  it("asks nobody to read their own explanation, or the first one, before they answer", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    db.me.groups = ["science-leads"]
    const { queryClient } = await open()
    const methodology = await card("Methodology")
    const question = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    const yes = () => question.findByRole("button", { name: "Yes, it still holds" })
    const theirs = explained("Table 2 loses two rows.")
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    expect(await yes()).toBeEnabled()
    await user.type(question.getByRole("textbox", { name: /^What does the change mean here/ }), " No more than that.")
    await user.click(question.getByRole("button", { name: "Save the explanation" }))
    await waitFor(() => expect(theirs.note).toBe("Table 2 loses two rows. No more than that."))
    expect(await question.findByText(theirs.note!, { selector: "blockquote" })).toBeInTheDocument()
    expect(question.queryByText(/while you had this open/)).not.toBeInTheDocument()
    await user.click(await yes())
    expect(await methodology.findByText("Ready to publish")).toBeInTheDocument()
  })

  it("says so when the change could not be read, and reads it again on request", async () => {
    const user = userEvent.setup()
    explained()
    actAs("jonas")
    server.use(http.get("/api/v1/deliverables/PFAS-DEL-2/versions", () => HttpResponse.json({ error: "the server is restarting" }, { status: 500 })))
    await open()
    const methodology = await card("Methodology")
    const question = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    expect(await question.findByText("Couldn't load version 2 of the reproducible analysis, so its link is missing here.")).toBeInTheDocument()
    expect(question.getByRole("button", { name: "Yes, it still holds" })).toBeDisabled()
    expect(question.getByText("You can answer once version 2 of the reproducible analysis has been read.")).toBeInTheDocument()
    expect(question.queryByText(/is loading/)).not.toBeInTheDocument()
    server.resetHandlers()
    await user.click(question.getByRole("button", { name: "Retry" }))
    expect(await question.findByRole("link", { name: /Open the change/ })).toBeInTheDocument()
    expect(question.getByRole("button", { name: "Yes, it still holds" })).toBeEnabled()
    expect(question.queryByText(/Couldn't load/)).not.toBeInTheDocument()
  })

  it("holds an answer when the question moved on to a newer version, until the reader has read it", async () => {
    const user = userEvent.setup()
    explained()
    actAs("jonas")
    const { queryClient } = await open()
    const methodology = await card("Methodology")
    const question = within(methodology.getByRole("region", { name: "Question about Reproducible analysis" }))
    await user.type(question.getByRole("textbox", { name: "Note" }), "Fine by me.")
    submitAs("ingerid", ANALYSIS, HASH, "Leaves out two counties.", `https://github.com/sunstoneinstitute/pfas-no-analysis/commit/${HASH}`)
    explained("Table 2 loses two rows.")
    const release = holdBack("/api/v1/deliverables/PFAS-DEL-2/versions")
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    expect(await question.findByText("Leaves out two counties.")).toBeInTheDocument()
    expect(question.getByRole("button", { name: "Yes, it still holds" })).toBeDisabled()
    await release()
    expect(await question.findByRole("alert")).toHaveTextContent("Version 3 of the reproducible analysis came in while you had this open. Read what changed before you answer.")
    expect(question.getByRole("button", { name: "Yes, it still holds" })).toBeDisabled()
    await user.click(question.getByRole("button", { name: "I have read what changed" }))
    expect(question.getByRole("heading", { level: 4 })).toHaveFocus()
    expect(question.getByRole("link", { name: /Open the change/ })).toHaveAttribute("href", expect.stringContaining(HASH))
    const sent = sentTo("POST", /\/approvals\/\d+\/decide$/)
    await user.click(question.getByRole("button", { name: "Yes, it still holds" }))
    expect(await methodology.findByText("Ready to publish")).toBeInTheDocument()
    expect(await sent()).toEqual([expect.objectContaining({ verdict: "approve", note: "Fine by me.", revision: "v1+PFAS-DEL-2@v3" })])
  })
})

describe("submitting a version", () => {
  it("takes the full hash out of a pasted commit link", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const sent = sentTo("POST", /\/versions$/)
    await open()
    const analysis = await card("Reproducible analysis")
    await user.click(await analysis.findByText("Submit a new version"))
    const form = within(analysis.getByRole("form", { name: "New version of Reproducible analysis" }))
    await user.click(form.getByLabelText("Link"))
    await user.paste(`https://github.com/sunstoneinstitute/pfas-no-analysis/commit/${HASH.toUpperCase()}?diff=split`)
    expect(form.getByLabelText("Exact version")).toHaveValue(HASH)
    await user.type(form.getByLabelText("What changed?"), "Adds the three late waterworks.")
    await user.click(form.getByRole("button", { name: "Submit this version" }))
    expect(await analysis.findByText("Version 3")).toBeInTheDocument()
    expect(await sent()).toEqual([expect.objectContaining({ ref: HASH, note: "Adds the three late waterworks." })])
    // The reader's own version is not news to them
    expect(analysis.queryByText(/came in while you had this open/)).not.toBeInTheDocument()
    expect(analysis.getByText("Waiting for an Analysis reviewer.")).toBeInTheDocument()
  })

  it("explains a shortened hash and refuses anything but a full one for the analysis", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const sent = sentTo("POST", /\/versions$/)
    await open()
    const analysis = await card("Reproducible analysis")
    await user.click(await analysis.findByText("Submit a new version"))
    const form = within(analysis.getByRole("form", { name: "New version of Reproducible analysis" }))
    await user.click(form.getByLabelText("Link"))
    await user.paste("https://github.com/sunstoneinstitute/pfas-no-analysis/commit/a94a8fe")
    expect(form.getByLabelText("Link")).toHaveAccessibleDescription(/shortened commit hash/)
    await user.type(form.getByLabelText("Exact version"), "main")
    await user.click(form.getByRole("button", { name: "Submit this version" }))
    expect(form.getByLabelText("Exact version")).toHaveAccessibleDescription(/needs the full commit hash, 40 characters/)
    expect(await sent()).toEqual([])
  })

  it("fingerprints a chosen file on this computer and does not upload it", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const urls: string[] = []
    await open()
    const dataset = await card("Dataset / data product")
    await user.click(await dataset.findByText("Submit a new version"))
    server.events.on("request:start", ({ request }) => void urls.push(request.url))
    const form = within(dataset.getByRole("form", { name: "New version of Dataset / data product" }))
    expect(form.getByText(/stays on your computer and is not uploaded/)).toBeInTheDocument()
    await user.upload(form.getByLabelText("Or use a file as the exact version"), new File(["test"], "pfas.csv", { type: "text/csv" }))
    await waitFor(() => expect(form.getByLabelText("Exact version")).toHaveValue("sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"))
    expect(form.getByText("Fingerprint of pfas.csv filled in above.")).toBeInTheDocument()
    await user.type(form.getByLabelText("Link"), "https://data.example.org/pfas-no-2")
    expect(urls).toEqual([])
    // The same file can be picked again after it changed, and the words above are about this version only
    expect((form.getByLabelText("Or use a file as the exact version") as HTMLInputElement).files).toHaveLength(0)
    await user.click(form.getByRole("button", { name: "Submit this version" }))
    expect(await dataset.findByText("Version 2")).toBeInTheDocument()
    await waitFor(() => expect(form.queryByText(/Fingerprint of pfas.csv/)).not.toBeInTheDocument())
  })

  it("says what has to be submitted first in place of the form", async () => {
    project.deliverables[REPORT].versions = []
    inStage("research", "report", "story")
    actAs("ingerid")
    await open()
    const story = await card("Story + social")
    expect(story.getByText("Story + social is built on Scientific report, which has no version yet; submit that first.")).toBeInTheDocument()
    expect(story.queryByText("Submit the first version")).not.toBeInTheDocument()
    expect(await (await card("Scientific report")).findByText("Submit the first version")).toBeInTheDocument()
  })

  it("waits for the sign-offs of what it is built on, and offers the first version once they are given", async () => {
    const user = userEvent.setup()
    inStage("research", "report", "story")
    const journalist = project.deliverables[REPORT].approvals.find((a) => a.lane === "report/journalist")!
    Object.assign(journalist, { state: "approved", resolving_actor: "marit", resolved_at: "2026-11-06T10:00:00Z" })
    actAs("jonas")
    const sent = sentTo("POST", /\/versions$/)
    await open()
    const story = await card("Story + social")
    expect(story.getByText("Story + social is built on Scientific report, which is not signed off yet; finish that first.")).toBeInTheDocument()
    expect(story.queryByText("Submit the first version")).not.toBeInTheDocument()

    // The last sign-off of the report, on the same page
    await user.click((await card("Scientific report")).getByRole("button", { name: "Approve version 1" }))
    await user.click(await story.findByText("Submit the first version"))
    expect(story.queryByText(/finish that first/)).not.toBeInTheDocument()
    const form = within(story.getByRole("form", { name: "New version of Story + social" }))
    await user.type(form.getByLabelText("Link"), LINK)
    await user.type(form.getByLabelText("Exact version"), "Draft 1")
    await user.click(form.getByRole("button", { name: "Submit this version" }))
    expect(await story.findByText("Version 1")).toBeInTheDocument()
    expect(await sent()).toEqual([expect.objectContaining({ ref: "Draft 1", url: LINK })])
  })

  it.each([
    {
      name: "no version of either",
      set: () => [ANALYSIS, METHODOLOGY].forEach((i) => (project.deliverables[i].versions = [])),
      says: "Reproducible analysis and Methodology, which have no version yet; submit those first.",
    },
    {
      name: "neither signed off",
      set: () => [ANALYSIS, METHODOLOGY].forEach((i) => signOffsOf(i, "awaiting")),
      says: "Reproducible analysis and Methodology, which are not signed off yet; finish those first.",
    },
    {
      name: "one without a version, the other not signed off",
      set: () => {
        project.deliverables[METHODOLOGY].versions = []
        signOffsOf(ANALYSIS, "awaiting")
      },
      says: "Methodology, which has no version yet, and Reproducible analysis, which is not signed off yet; finish those first.",
    },
  ])("names what has to come first, with $name", async ({ set, says }) => {
    project.deliverables[REPORT].versions = []
    set()
    actAs("ingerid")
    await open()
    const report = await card("Scientific report")
    expect(report.getByText(`Scientific report is built on ${says}`)).toBeInTheDocument()
    expect(report.queryByText("Submit the first version")).not.toBeInTheDocument()
    expect(() => submitAs("ingerid", REPORT, "Draft 1")).toThrow(`Scientific report is built on ${says.slice(0, -1)}`)
  })

  it("takes a first version on any signed-off version of what it is built on, and later ones without asking", async () => {
    // Version 1 of the analysis is signed off, version 2 is not
    project.deliverables[REPORT].versions = []
    actAs("ingerid")
    const { queryClient } = await open()
    const report = await card("Scientific report")
    expect(await report.findByText("Submit the first version")).toBeInTheDocument()

    submitAs("ingerid", REPORT, "Draft 1")
    signOffsOf(ANALYSIS, "awaiting")
    await act(() => queryClient.invalidateQueries())
    expect(await report.findByText("Submit a new version")).toBeInTheDocument()
    expect(report.queryByText(/not signed off yet/)).not.toBeInTheDocument()
  })

  it("counts a sign-off added by hand until it is withdrawn, on the version it was asked for too", async () => {
    inStage("research", "report", "story")
    const waits = "Story + social is built on Scientific report, which is not signed off yet; finish that first."
    const report = project.deliverables[REPORT]
    signOffsOf(REPORT, "approved")
    const legal = newApproval({ entity_kind: "deliverable", entity_id: report.id, lane: "legal", required_role: "publishers", subject_revision: "v1", created_by: "tomas", created_at: "2026-11-06T10:00:00Z" })
    report.approvals.push(legal)
    // It goes along to version 2, which asks for all of them again
    submitAs("tomas", REPORT, "Draft 2")
    expect(legal.subject_revision).toBe("v2")
    actAs("tomas")
    const { queryClient } = await open()
    const story = await card("Story + social")
    expect(story.getByText(waits)).toBeInTheDocument()

    withdraw(report, legal, "The lawyer read it.")
    await act(() => queryClient.invalidateQueries())
    expect(await story.findByText("Submit the first version")).toBeInTheDocument()
    expect(story.queryByText(waits)).not.toBeInTheDocument()
  })

  it("waits again when a no opened the sign-offs of what it is built on", async () => {
    project.deliverables[REPORT].versions = []
    const question = explained()
    actAs("jonas")
    decideVersion(project, project.deliverables[METHODOLOGY], question, {
      verdict: "request_changes", note: "Look at table 2.", revision: question.subject_revision, note_sha256: shaOf(question.note), decision_sha256: decisionSha(question),
    })
    actAs("ingerid")
    await open()
    expect((await card("Scientific report")).getByText("Scientific report is built on Methodology, which is not signed off yet; finish that first.")).toBeInTheDocument()
  })

  it("asks for an https link together with whatever else is missing", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const sent = sentTo("POST", /\/versions$/)
    await open()
    const report = await card("Scientific report")
    await user.click(await report.findByText("Submit a new version"))
    const link = report.getByLabelText("Link")
    const submit = () => user.click(report.getByRole("button", { name: "Submit this version" }))
    expect(link).not.toHaveAccessibleDescription(/Paste/)
    await submit()
    expect(link).toHaveAccessibleDescription(/Paste the link where people can open this version, starting with https:\/\/$/)
    expect(report.getByLabelText("Exact version")).toHaveAccessibleDescription(/Say which version this is/)
    await waitFor(() => expect(link).toHaveFocus())

    await user.type(report.getByLabelText("Exact version"), "Draft 2")
    for (const typed of ["http://docs.example.org/next", "docs.example.org/next", "https://"]) {
      await user.clear(link)
      await user.type(link, typed)
      await submit()
      expect(link).toHaveAccessibleDescription(/Paste the whole address, starting with https:\/\/$/)
    }
    expect(await sent()).toEqual([])

    await user.clear(link)
    await user.type(link, LINK)
    expect(link).not.toBeInvalid()
    await submit()
    expect(await report.findByText("Version 2")).toBeInTheDocument()
    expect(await sent()).toEqual([expect.objectContaining({ url: LINK, ref: "Draft 2" })])
  })

  it("takes the hash out of an http commit link, and still asks for the https one", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const sent = sentTo("POST", /\/versions$/)
    await open()
    const analysis = await card("Reproducible analysis")
    await user.click(await analysis.findByText("Submit a new version"))
    const link = analysis.getByLabelText("Link")
    await user.click(analysis.getByRole("button", { name: "Submit this version" }))
    expect(link).toHaveAccessibleDescription(/Paste the link to the commit on GitHub, starting with https:\/\/$/)
    await user.click(link)
    await user.paste(`http://github.com/sunstoneinstitute/pfas-no-analysis/commit/${HASH}`)
    expect(analysis.getByLabelText("Exact version")).toHaveValue(HASH)
    await user.click(analysis.getByRole("button", { name: "Submit this version" }))
    expect(link).toHaveAccessibleDescription(/Paste the whole address, starting with https:\/\/$/)
    expect(analysis.getByLabelText("Exact version")).not.toBeInvalid()
    expect(await sent()).toEqual([])
  })

  it("shows the server's words about the link, under the field when it names it", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const words = "the address must be a full one that starts with https://"
    let fields: Record<string, string> | undefined
    server.use(http.post("/api/v1/deliverables/:id/versions", () => HttpResponse.json({ error: words, fields }, { status: 422 })))
    await open()
    const report = await card("Scientific report")
    await user.click(await report.findByText("Submit a new version"))
    await user.type(report.getByLabelText("Link"), LINK)
    await user.type(report.getByLabelText("Exact version"), "Draft 2")
    await user.click(report.getByRole("button", { name: "Submit this version" }))
    expect(await report.findByRole("alert")).toHaveTextContent(/address must be a full one/)
    expect(report.getByLabelText("Link")).not.toBeInvalid()
    fields = { url: words }
    await user.click(report.getByRole("button", { name: "Submit this version" }))
    await waitFor(() => expect(report.getByLabelText("Link")).toHaveAccessibleDescription(new RegExp(`${words}$`)))
    expect(report.getByLabelText("Exact version")).toHaveValue("Draft 2")
  })

  it("shows a version from before links were asked for without one", async () => {
    const user = userEvent.setup()
    for (const v of project.deliverables[ANALYSIS].versions) v.url = ""
    explained()
    actAs("jonas")
    await open()
    const analysis = await card("Reproducible analysis")
    expect(await analysis.findByText("Version 2")).toBeInTheDocument()
    await user.click(analysis.getByText("Earlier versions"))
    expect(await analysis.findByText(/Liv Dahl approved it/)).toBeInTheDocument()
    expect(analysis.queryByRole("link", { name: /Open it/ })).not.toBeInTheDocument()
    // The question about it can still be answered
    const question = within((await card("Methodology")).getByRole("region", { name: "Question about Reproducible analysis" }))
    expect(question.queryByRole("link", { name: /Open the change/ })).not.toBeInTheDocument()
    expect(question.getByRole("button", { name: "Yes, it still holds" })).toBeEnabled()
  })

  it("keeps what was typed when no answer comes, and says to look first", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    await open()
    const report = await card("Scientific report")
    await user.click(await report.findByText("Submit a new version"))
    await user.type(report.getByLabelText("Link"), LINK)
    await user.type(report.getByLabelText("Exact version"), "Draft 2")
    server.use(http.post("/api/v1/deliverables/:id/versions", () => HttpResponse.error()))
    await user.click(report.getByRole("button", { name: "Submit this version" }))
    expect(await report.findByRole("alert")).toHaveTextContent("The server did not answer, so it is not known whether this was recorded. The page has been read again, so look there before you try again.")
    expect(report.getByLabelText("Exact version")).toHaveValue("Draft 2")
    expect(report.getByRole("button", { name: "Submit this version" })).toHaveFocus()
  })

  it("says when a deliverable opens, and takes no version before that", async () => {
    actAs("ingerid")
    await open()
    const story = await card("Story + social")
    expect(story.getByText("Opens in Story")).toBeInTheDocument()
    expect(story.getByText("The first version can come in once the project is in Story and everything it is built on is finished. It then needs sign-off by an Editor, a Domain Expert, a Data Scientist and a Publisher.")).toBeInTheDocument()
    expect(await (await card("Scientific report")).findByText("Submit a new version")).toBeInTheDocument()
    expect(story.queryByText("Submit the first version")).not.toBeInTheDocument()
  })

  it("names only the stage when everything a deliverable is built on is finished", async () => {
    signOffsOf(REPORT, "approved")
    actAs("ingerid")
    await open()
    expect((await card("Story + social")).getByText(/^The first version can come in once the project is in Story\. It then needs/)).toBeInTheDocument()
  })

  it("keeps the versions of a stage the project went back from, and takes no new one until it is there again", async () => {
    inStage("research", "report", "research")
    actAs("ingerid")
    await open()
    const report = await card("Scientific report")
    expect(report.getByText("New versions can come in once the project is back in Report.")).toBeInTheDocument()
    expect(report.queryByText("Submit a new version")).not.toBeInTheDocument()
    expect(await (await card("Reproducible analysis")).findByText("Submit a new version")).toBeInTheDocument()
  })

  it("keeps a version being written when the project goes back a stage, until it can be sent", async () => {
    const user = userEvent.setup()
    actAs("tomas")
    const { queryClient } = await open()
    const report = await card("Scientific report")
    await user.click(await report.findByText("Submit a new version"))
    const field = report.getByLabelText("What changed?")
    await user.type(field, "Two wells more.")
    project.history.push({ stage: "research", reason: "The data changed.", decided_at: "2026-11-07T10:00:00Z" })
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    const form = within(await report.findByRole("form", { name: "New version of Scientific report" }))
    expect(await form.findByText("New versions can come in once the project is back in Report.")).toBeInTheDocument()
    expect(form.getByRole("button", { name: "Submit this version" })).toBeDisabled()
    expect(field).toHaveValue("Two wells more.")
    expect(field).toHaveFocus()

    project.history.push({ stage: "report", reason: "", decided_at: "2026-11-07T11:00:00Z" })
    await act(() => queryClient.invalidateQueries({ queryKey: ["projects", "stage"] }))
    await waitFor(() => expect(form.getByRole("button", { name: "Submit this version" })).toBeEnabled())
    await user.type(form.getByLabelText("Link"), LINK)
    await user.type(form.getByLabelText("Exact version"), "Draft 2")
    await user.click(form.getByRole("button", { name: "Submit this version" }))
    expect(await report.findByText("Version 2")).toBeInTheDocument()
    await waitFor(() => expect(report.getByLabelText("What changed?")).not.toBeVisible())
    expect(report.getByLabelText("What changed?")).toHaveValue("")
  })

  it("names every field in its cards for a screen reader", async () => {
    const user = userEvent.setup()
    db.me.groups = ["domain-experts", "publishers", "editors", "science-leads"]
    inStage("research", "report", "story")
    actAs("ingerid")
    const { container } = await open()
    await card("Story + social")
    for (const summary of container.querySelectorAll("summary")) await user.click(summary)
    const fields = await screen.findAllByRole("textbox")
    expect(container.querySelectorAll("textarea").length).toBeGreaterThan(4)
    for (const field of fields) expect(field).toHaveAccessibleName()
    for (const box of container.querySelectorAll("textarea")) expect(box.labels).toHaveLength(1)
  })

  it("asks for a commit where the process does, whatever the deliverable is called", async () => {
    const user = userEvent.setup()
    project.deliverables[ANALYSIS].name = "Model runs"
    for (const d of project.deliverables) d.builtOn = d.builtOn.map((n) => (n === "Reproducible analysis" ? "Model runs" : n))
    actAs("ingerid")
    await open()
    const runs = await card("Model runs")
    await user.click(await runs.findByText("Submit a new version"))
    expect(runs.getByLabelText("Exact version")).toHaveAccessibleDescription(/The full commit hash/)
  })

  it("shows the server's words when a version is refused", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    await open()
    const report = await card("Scientific report")
    await user.click(await report.findByText("Submit a new version"))
    await user.type(report.getByLabelText("Link"), LINK)
    await user.type(report.getByLabelText("Exact version"), "Draft 1")
    await user.click(report.getByRole("button", { name: "Submit this version" }))
    expect(await report.findByText(/Draft 1 is already the current version of Scientific report/)).toBeInTheDocument()
    expect(project.deliverables[REPORT].versions).toHaveLength(1)
  })

  it("is for the Crew only", async () => {
    db.participants.pfas = db.participants.pfas.filter((m) => m.actor !== "marit")
    actAs("marit")
    await open()
    await card("Reproducible analysis")
    expect(screen.queryByText("Submit a new version")).not.toBeInTheDocument()
    expect(await screen.findByText(/Only the Crew submits versions/)).toBeInTheDocument()
  })
})

describe("publishing and history", () => {
  it("reports a signed-off version as published", async () => {
    const user = userEvent.setup()
    signEverythingOff()
    actAs("marit")
    const sent = sentTo("POST", /\/report$/)
    await open()
    const report = await card("Scientific report")
    expect(report.getByText("Ready to publish")).toBeInTheDocument()
    await twoSteps(user, report, "Report as published")
    expect(await report.findByText("Published")).toBeInTheDocument()
    expect(report.getByText(/^Live since/)).toBeInTheDocument()
    expect(await sent()).toEqual([expect.objectContaining({ state: "published", version: "v1" })])
  })

  it("keeps saying why a report was refused when the newer version it met cannot go out yet", async () => {
    const user = userEvent.setup()
    signEverythingOff()
    actAs("marit")
    await open()
    const report = await card("Scientific report")
    submitAs("tomas", REPORT, "Draft 2")
    await twoSteps(user, report, "Report as published")
    expect(await report.findByText("Version 2")).toBeInTheDocument()
    expect(report.queryByRole("button", { name: "Report as published" })).not.toBeInTheDocument()
    const refusal = () => report.getAllByRole("alert").find((a) => /v1 is not the current version.*Nothing was recorded\./.test(a.textContent ?? ""))
    expect(refusal()).toBeDefined()
    await waitFor(() => expect(report.getByRole("heading", { level: 3 })).toHaveFocus())
  })

  it("offers no publishing while a sign-off is missing", async () => {
    actAs("marit")
    await open()
    expect((await card("Scientific report")).queryByRole("button", { name: "Report as published" })).not.toBeInTheDocument()
  })

  it("says so when an older version is live, or one without its sign-offs", async () => {
    project.deliverables[ANALYSIS].live = { version: "v1", at: "2026-10-23T10:00:00Z" }
    project.deliverables[REPORT].live = { version: "v1", at: "2026-11-07T10:00:00Z" }
    actAs("marit")
    await open()
    expect(await (await card("Reproducible analysis")).findByText(/Version 1 is live, not this one/)).toBeInTheDocument()
    const report = await card("Scientific report")
    expect(await report.findByText("Live without its sign-offs")).toBeInTheDocument()
    expect(report.getByText("Version 1 is already live without every sign-off, so it does not count as published.")).toBeInTheDocument()
  })

  it("keeps earlier versions with who signed them off", async () => {
    const user = userEvent.setup()
    actAs("marit")
    await open()
    const analysis = await card("Reproducible analysis")
    await user.click(await analysis.findByText("Earlier versions"))
    expect(await analysis.findByText(/Liv Dahl approved it/)).toBeInTheDocument()
    expect(analysis.getByText(/It covers this version only/)).toBeInTheDocument()
    expect(analysis.getByText("4b825dc642cb6eb9a060e54bf8d69288fbee4904")).toBeInTheDocument()
  })

  it("names the exact version beside its plain name", async () => {
    await open()
    expect(project.deliverables[DATASET].versions).toHaveLength(1)
    expect(await (await card("Methodology")).findByText("Methodology, 26 October")).toBeInTheDocument()
    expect(project.deliverables[METHODOLOGY].versions).toHaveLength(1)
  })
})
