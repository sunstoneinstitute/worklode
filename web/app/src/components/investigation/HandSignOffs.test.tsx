import { screen, waitFor, within } from "@testing-library/react"
import userEvent, { type UserEvent } from "@testing-library/user-event"
import { HttpResponse, getResponse, http } from "msw"
import { beforeEach, describe, expect, it } from "vitest"
import { stageKeys } from "@/api/stage"
import { handlers } from "@/mocks/all"
import { type Investigation, investigations, newApproval } from "@/mocks/investigation"
import { server } from "@/mocks/node"
import { seedExampleProject } from "@/mocks/pages/stage"
import { actAs } from "@/mocks/people"
import { renderApp } from "@/test/render"

// The sign-offs people add beside the review flow's (WL-REQ-1607): on the
// Deliverables page, on an approval's own page, and in a deliverable's history.
// ingerid leads the example project; tomas and liv are on its Crew.
let project: Investigation

beforeEach(() => {
  seedExampleProject()
  project = investigations.get("pfas")!
})

const page = "/projects/pfas/deliverables"
const TITLE = "Sign-offs added by hand"

/** What tomas asked for on the current version of the dataset */
function asked(fields: Parameters<typeof newApproval>[0] = {}) {
  const dataset = project.deliverables[0]
  const row = newApproval({
    entity_kind: "deliverable", entity_id: dataset.id, lane: "legal", required_role: "lawyers", subject_revision: "v1", created_by: "tomas", ...fields,
  })
  dataset.approvals.push(row)
  return row
}

/** The server records the write, and its answer never comes */
const recordedUnheard = (route: string) =>
  http.post(route, async ({ request }) => {
    await getResponse(handlers, request)
    return HttpResponse.error()
  })

const section = async () => within(await screen.findByRole("region", { name: TITLE }))

async function openForm(user: UserEvent) {
  await user.click((await section()).getByText("Add a sign-off", { selector: "summary" }))
  return within(screen.getByRole("form", { name: "Add a sign-off" }))
}

async function pick(user: UserEvent, box: HTMLElement, name: string) {
  await user.click(box)
  await user.click(await screen.findByRole("option", { name }))
}

describe("the sign-offs added by hand, on the Deliverables page", () => {
  it("are withdrawn in two steps by whoever asked for one, with a reason", async () => {
    asked()
    actAs("tomas")
    const user = userEvent.setup()
    await renderApp(page)
    const row = within(await (await section()).findByRole("listitem"))
    expect(row.getByRole("link")).toHaveTextContent("Dataset / data product: legal")
    expect(row.getByText(/Asked of/)).toHaveTextContent(/Asked of anyone in lawyers\. Added by you, /)

    await user.click(row.getByRole("button", { name: "Withdraw this sign-off" }))
    await user.click(row.getByRole("button", { name: "Withdraw it" }))
    expect(await row.findByRole("alert")).toHaveTextContent("Say why this sign-off is no longer needed.")
    expect(project.deliverables[0].approvals).toHaveLength(1)

    await user.type(row.getByRole("textbox"), "The lawyers read it last week")
    await user.click(row.getByRole("button", { name: "Withdraw it" }))
    await waitFor(() => expect(screen.queryByRole("list", { name: TITLE })).toBeNull())
    expect(project.deliverables[0].approvals).toEqual([])
    expect(await screen.findByText("Withdrew the sign-off “legal” of Dataset / data product")).toBeInTheDocument()
  })

  it("count as withdrawn when only the answer got lost", async () => {
    asked()
    actAs("tomas")
    const user = userEvent.setup()
    server.use(recordedUnheard("/api/v1/approvals/:id/withdraw"))
    await renderApp(page)
    const row = within(await (await section()).findByRole("listitem"))
    await user.click(row.getByRole("button", { name: "Withdraw this sign-off" }))
    await user.type(row.getByRole("textbox"), "The lawyers read it last week")
    await user.click(row.getByRole("button", { name: "Withdraw it" }))
    expect(await screen.findByText("Withdrew the sign-off “legal” of Dataset / data product")).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByRole("list", { name: TITLE })).toBeNull())
    expect(screen.queryByText(/not known whether|What you had written/)).toBeNull()
  })

  it("can be left as they are after the first step", async () => {
    asked()
    actAs("ingerid")
    const user = userEvent.setup()
    await renderApp(page)
    const row = within(await (await section()).findByRole("listitem"))
    await user.click(row.getByRole("button", { name: "Withdraw this sign-off" }))
    await user.click(row.getByRole("button", { name: "Cancel" }))
    expect(row.getByRole("button", { name: "Withdraw this sign-off" })).toHaveFocus()
    expect(project.deliverables[0].approvals).toHaveLength(1)
  })

  it("say who may withdraw one, and never list the review flow's or a given one", async () => {
    asked()
    asked({ lane: "numbers", state: "approved", resolving_actor: "liv" })
    actAs("liv")
    await renderApp(page)
    const row = within(await (await section()).findByRole("listitem"))
    expect(row.getByText(/^Only Tomas Lind, who asked for this sign-off, the project's lead/)).toBeInTheDocument()
    expect(row.queryByRole("button")).toBeNull()
  })

  it("tell those without a name apart by whom they ask, and are withdrawn one by one", async () => {
    asked({ lane: "" })
    asked({ lane: "by-hand/person:liv", required_role: null, required_actor: "liv" })
    actAs("tomas")
    const user = userEvent.setup()
    await renderApp(page)
    const list = async () => within(await screen.findByRole("list", { name: TITLE })).getAllByRole("listitem")
    const [lawyers, liv] = await list()
    for (const [row, who] of [[lawyers, "anyone in lawyers"], [liv, "Liv Dahl"]] as const) {
      expect(within(row).getByRole("link")).toHaveTextContent("Dataset / data product: sign-off without a name")
      expect(row).toHaveTextContent(`Asked of ${who}.`)
    }
    await user.click(within(liv).getByRole("button", { name: "Withdraw this sign-off" }))
    await user.type(within(liv).getByRole("textbox"), "Liv is away")
    await user.click(within(liv).getByRole("button", { name: "Withdraw it" }))
    expect(await screen.findByText("Withdrew the sign-off of Dataset / data product")).toBeInTheDocument()
    await waitFor(async () => expect(await list()).toHaveLength(1))
    expect(project.deliverables[0].approvals).toMatchObject([{ lane: "", required_role: "lawyers" }])
    expect(document.body).not.toHaveTextContent("by-hand")
  })

  it("cannot be withdrawn once somebody asked for changes, and say what helps", async () => {
    asked({ state: "changes_requested", resolving_actor: "liv" })
    actAs("tomas")
    await renderApp(page)
    const row = within(await (await section()).findByRole("listitem"))
    expect(row.getByText(/^Changes were asked for, and that stays with this version\. Submit a new version/)).toBeInTheDocument()
    expect(row.queryByRole("button")).toBeNull()
  })

  it("show nothing to someone who can neither add nor withdraw one", async () => {
    actAs("actor-1")
    const { queryClient } = await renderApp(page)
    await waitFor(() => expect(queryClient.isFetching()).toBe(0))
    expect(queryClient.getQueriesData({ queryKey: stageKeys.stage("pfas") })).toHaveLength(1)
    expect(screen.queryByRole("region", { name: TITLE })).toBeNull()
  })

  it("offer nothing on a closed project", async () => {
    asked()
    project.closed = { at: "2026-12-05T10:00:00Z", by: "ingerid" }
    actAs("ingerid")
    const { queryClient } = await renderApp(page)
    await waitFor(() => expect(queryClient.isFetching()).toBe(0))
    expect(queryClient.getQueriesData({ queryKey: stageKeys.stage("pfas") })).toHaveLength(1)
    expect(screen.queryByRole("region", { name: TITLE })).toBeNull()
  })

  it("are never asked for on an engineering project", async () => {
    const urls: string[] = []
    server.events.on("request:start", ({ request }) => {
      if (/\/(stage|approvals)\b/.test(request.url)) urls.push(request.url)
    })
    await renderApp("/projects/p1/deliverables")
    await screen.findByRole("list", { name: "Deliverables of Internal review" })
    expect(screen.queryByRole("region", { name: TITLE })).toBeNull()
    expect(urls).toEqual([])
    server.events.removeAllListeners()
  })
})

describe("adding a sign-off by hand", () => {
  it("is closed until opened, and names the roles the review flow uses", async () => {
    actAs("tomas")
    const user = userEvent.setup()
    await renderApp(page)
    expect((await section()).getByText("Add a sign-off", { selector: "summary" }).closest("details")).not.toHaveAttribute("open")
    const form = await openForm(user)
    const used = within(form.getByRole("group", { name: /Roles this project's review flow already uses/ }))
    expect(used.getAllByRole("button").map((b) => b.textContent)).toEqual([
      "analysis-reviewers", "data-scientists", "domain-experts", "editors", "journalists", "publishers", "report-buddies", "science-leads",
    ])

    await user.type(form.getByRole("textbox", { name: "Role" }), "editor")
    expect(form.getByRole("status")).toHaveTextContent("The review flow does not use a role called “editor”. Check the spelling")
    await user.click(used.getByRole("button", { name: "editors" }))
    expect(form.getByRole("textbox", { name: "Role" })).toHaveValue("editors")
    expect(form.queryByRole("status")).toBeNull()
  })

  it("says what is missing, then asks a role, and closes again", async () => {
    actAs("tomas")
    const user = userEvent.setup()
    await renderApp(page)
    const form = await openForm(user)
    await user.click(form.getByRole("button", { name: "Add the sign-off" }))
    for (const missing of ["Pick the deliverable.", "Give the sign-off a name.", "Name the role."]) expect(form.getByText(missing)).toBeInTheDocument()

    await pick(user, form.getByRole("combobox", { name: "Deliverable" }), "Dataset / data product")
    await user.type(form.getByRole("textbox", { name: "Name" }), " legal ")
    await user.click(form.getByRole("button", { name: "editors" }))
    await user.click(form.getByRole("button", { name: "Add the sign-off" }))

    expect(within(await screen.findByRole("list", { name: TITLE })).getByRole("link")).toHaveTextContent("Dataset / data product: legal")
    expect(project.deliverables[0].approvals[0]).toMatchObject({ lane: "legal", required_role: "editors", required_actor: null, subject_revision: "v1", created_by: "tomas" })
    expect((await section()).getByText("Add a sign-off", { selector: "summary" }).closest("details")).not.toHaveAttribute("open")
    expect(screen.getByRole("textbox", { name: "Name", hidden: true })).toHaveValue("")
  })

  it("counts as added when only the answer got lost", async () => {
    actAs("tomas")
    const user = userEvent.setup()
    server.use(recordedUnheard("/api/v1/approvals"))
    await renderApp(page)
    const form = await openForm(user)
    await pick(user, form.getByRole("combobox", { name: "Deliverable" }), "Dataset / data product")
    await user.type(form.getByRole("textbox", { name: "Name" }), "legal")
    await user.click(form.getByRole("button", { name: "editors" }))
    await user.click(form.getByRole("button", { name: "Add the sign-off" }))
    expect(within(await screen.findByRole("list", { name: TITLE })).getByRole("link")).toHaveTextContent("Dataset / data product: legal")
    expect(await screen.findByText("Dataset / data product now also waits for the sign-off “legal”")).toBeInTheDocument()
    await waitFor(() => expect(screen.getByRole("textbox", { name: "Name", hidden: true })).toHaveValue(""))
    expect(screen.queryByText(/not known whether|What you had written/)).toBeNull()
    expect(project.deliverables[0].approvals).toHaveLength(1)
  })

  it("can ask one person, and never the role that was typed before", async () => {
    actAs("tomas")
    const user = userEvent.setup()
    await renderApp(page)
    const form = await openForm(user)
    await pick(user, form.getByRole("combobox", { name: "Deliverable" }), "Methodology")
    await user.type(form.getByRole("textbox", { name: "Name" }), "second look")
    await user.type(form.getByRole("textbox", { name: "Role" }), "editors")
    await user.click(form.getByRole("radio", { name: /One person/ }))
    await user.click(form.getByRole("button", { name: "Add the sign-off" }))
    expect(form.getByText("Pick the person.")).toBeInTheDocument()
    await pick(user, form.getByRole("combobox", { name: "Person" }), "Liv Dahl")
    await user.click(form.getByRole("button", { name: "Add the sign-off" }))
    await screen.findByRole("list", { name: TITLE })
    expect(project.deliverables[2].approvals.at(-1)).toMatchObject({ lane: "second look", required_role: null, required_actor: "liv" })
  })

  it("keeps what was typed when the name is taken or the server says no", async () => {
    asked()
    actAs("tomas")
    const user = userEvent.setup()
    await renderApp(page)
    const form = await openForm(user)
    await pick(user, form.getByRole("combobox", { name: "Deliverable" }), "Dataset / data product")
    await user.type(form.getByRole("textbox", { name: "Name" }), "legal")
    await user.type(form.getByRole("textbox", { name: "Role" }), "lawyers")
    await user.click(form.getByRole("button", { name: "Add the sign-off" }))
    expect(await form.findByRole("alert")).toHaveTextContent("already has a sign-off called “legal”: choose another name. Nothing was recorded.")

    await user.clear(form.getByRole("textbox", { name: "Role" }))
    await user.type(form.getByRole("textbox", { name: "Role" }), "editors")
    await user.click(form.getByRole("button", { name: "Add the sign-off" }))
    await waitFor(() => expect(form.getByRole("alert")).toHaveTextContent("called “legal”, asked of the lawyers: choose another name for yours. Nothing was recorded."))

    server.use(http.post("/api/v1/approvals", () => HttpResponse.json({ error: "this project is closed" }, { status: 409 })))
    await user.click(form.getByRole("button", { name: "Add the sign-off" }))
    await waitFor(() => expect(form.getByRole("alert")).toHaveTextContent("This project is closed. Nothing was recorded."))
    expect(form.getByRole("textbox", { name: "Name" })).toHaveValue("legal")
    expect(project.deliverables[0].approvals).toHaveLength(1)
  })
})

describe("a sign-off added by hand, on its own page", () => {
  it("is withdrawn there, and leads back to the deliverables", async () => {
    const row = asked()
    actAs("tomas")
    const user = userEvent.setup()
    await renderApp(`/approvals/${row.id}`)
    const part = within(await screen.findByRole("region", { name: "Added by hand" }))
    await user.click(part.getByRole("button", { name: "Withdraw this sign-off" }))
    await user.type(part.getByRole("textbox", { name: "Why is this sign-off no longer needed?" }), "Not needed")
    await user.click(part.getByRole("button", { name: "Withdraw it" }))
    expect(await screen.findByRole("heading", { level: 1, name: "Deliverables" })).toBeInTheDocument()
    expect(screen.queryByText(/not found/i)).toBeNull()
    expect(project.deliverables[0].approvals).toEqual([])
  })

  it("offers no way to withdraw one the review flow asks for", async () => {
    const flows = project.deliverables[3].approvals[0]
    actAs("ingerid")
    await renderApp(`/approvals/${flows.id}`)
    expect(await screen.findByRole("region", { name: "Decision" })).toBeInTheDocument()
    expect(screen.queryByRole("region", { name: "Added by hand" })).toBeNull()
  })
})

describe("a deliverable's history", () => {
  it("keeps the withdrawn sign-offs with who withdrew them and why", async () => {
    const rows = [asked(), asked({ lane: "by-hand/role:lawyers" })]
    actAs("ingerid")
    const user = userEvent.setup()
    for (const row of rows) {
      const { unmount } = await renderApp(`/approvals/${row.id}`)
      const part = within(await screen.findByRole("region", { name: "Added by hand" }))
      await user.click(part.getByRole("button", { name: "Withdraw this sign-off" }))
      await user.type(part.getByRole("textbox"), "The lawyers left the project")
      await user.click(part.getByRole("button", { name: "Withdraw it" }))
      await screen.findByRole("heading", { level: 1, name: "Deliverables" })
      unmount()
    }

    await renderApp("/projects/pfas")
    const card = within((await screen.findByRole("heading", { level: 3, name: "Dataset / data product" })).closest("li")!)
    await user.click(card.getByText("Withdrawn sign-offs"))
    const [last, first] = within(card.getByText("Withdrawn sign-offs").closest("details")!).getAllByRole("listitem")
    expect(last).toHaveTextContent("Sign-off without a name, asked of someone in the Lawyers role on version 1.")
    expect(first).toHaveTextContent("legal, asked of someone in the Lawyers role on version 1.")
    expect(first).toHaveTextContent(/You withdrew it, /)
    expect(first).toHaveTextContent("The lawyers left the project")
  })
})
