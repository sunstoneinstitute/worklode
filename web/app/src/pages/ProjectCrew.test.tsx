import { screen, waitFor, within } from "@testing-library/react"
import userEvent, { type UserEvent } from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { db } from "@/mocks/db"
import { investigations } from "@/mocks/investigation"
import { server } from "@/mocks/node"
import { seedExampleProject } from "@/mocks/pages/stage"
import { actAs } from "@/mocks/people"
import { renderApp } from "@/test/render"

afterEach(() => server.events.removeAllListeners())

/** The bodies sent to one route */
function sentTo(method: string, path: RegExp) {
  const bodies: Promise<unknown>[] = []
  server.events.on("request:start", ({ request }) => {
    if (request.method === method && path.test(new URL(request.url).pathname)) bodies.push(request.clone().json())
  })
  return () => Promise.all(bodies)
}

async function member(name: string) {
  const list = await screen.findByRole("list", { name: "Crew members" })
  return within((await within(list).findByText(name)).closest("li")!)
}

async function pick(user: UserEvent, scope: ReturnType<typeof within>, label: string, option: string) {
  await user.click(scope.getByLabelText(label))
  await user.click(screen.getByRole("option", { name: option }))
}

async function twoSteps(user: UserEvent, scope: ReturnType<typeof within>, first: string) {
  await user.click(scope.getByRole("button", { name: first }))
  await user.click(scope.getByRole("button", { name: "Confirm" }))
}

describe("the Crew of any project", () => {
  it("shows the lead first, marked and without Remove", async () => {
    await renderApp("/projects/p1/crew")
    const lead = await member("Stig Bakken")
    expect(lead.getByText("Lead")).toBeInTheDocument()
    expect(lead.queryByRole("button", { name: "Remove" })).not.toBeInTheDocument()
    const ada = await member("Ada Lovelace")
    expect(ada.getByText("Member")).toBeInTheDocument()
    expect(ada.getByRole("button", { name: "Remove" })).toBeInTheDocument()
  })

  it("adds a person in a role and shows them", async () => {
    const user = userEvent.setup()
    const sent = sentTo("POST", /\/participants$/)
    await renderApp("/projects/p1/crew")
    const form = within(await screen.findByRole("form", { name: "Add someone to the Crew" }))
    await user.click(form.getByRole("button", { name: "Add to the Crew" }))
    expect(form.getByLabelText("Person")).toHaveAccessibleDescription(/Pick who joins the Crew/)
    await pick(user, form, "Person", "Bob")
    await pick(user, form, "Role", "Science Lead")
    await user.click(form.getByRole("button", { name: "Add to the Crew" }))
    expect((await member("Bob")).getByText("Science Lead")).toBeInTheDocument()
    expect(await sent()).toEqual([{ actor: "bob", role: "science-lead", lead: false }])
  })

  it("gives someone on the Crew one more role, but not the same twice", async () => {
    const user = userEvent.setup()
    const sent = sentTo("POST", /\/participants$/)
    await renderApp("/projects/p1/crew")
    const form = within(await screen.findByRole("form", { name: "Add someone to the Crew" }))
    await pick(user, form, "Person", "Ada Lovelace")
    await user.click(form.getByRole("button", { name: "Add this role" }))
    expect(form.getByLabelText("Role")).toHaveAccessibleDescription(/Ada Lovelace already has this role/)
    expect(await sent()).toEqual([])
    await pick(user, form, "Role", "Editor")
    await user.click(form.getByRole("button", { name: "Add this role" }))
    expect(await (await member("Ada Lovelace")).findByText("Member, Editor")).toBeInTheDocument()
  })

  it("shows what someone still owns when their removal is refused", async () => {
    const user = userEvent.setup()
    db.tasks[1].assignee = "ada"
    await renderApp("/projects/p1/crew")
    const ada = await member("Ada Lovelace")
    await twoSteps(user, ada, "Remove")
    expect(await ada.findByText(/still owns open work on this project; give it to somebody else or finish it first: task WL-2 \(Audit icon set\)/)).toBeInTheDocument()
  })

  it("removes someone", async () => {
    const user = userEvent.setup()
    await renderApp("/projects/p1/crew")
    await twoSteps(user, await member("Ada Lovelace"), "Remove")
    await waitFor(() => expect(within(screen.getByRole("list", { name: "Crew members" })).queryByText("Ada Lovelace")).not.toBeInTheDocument())
  })

  it("asks for a lead when there is none", async () => {
    const user = userEvent.setup()
    db.participants.p2 = []
    await renderApp("/projects/p2/crew")
    expect(await screen.findByText("No Crew yet. Add the lead first.")).toBeInTheDocument()
    const form = within(screen.getByRole("form", { name: "Add someone to the Crew" }))
    await pick(user, form, "Person", "Bob")
    await user.click(form.getByLabelText("They lead the project"))
    await user.click(form.getByRole("button", { name: "Add to the Crew" }))
    expect((await member("Bob")).getByText("Lead")).toBeInTheDocument()
    expect(form.queryByLabelText("They lead the project")).not.toBeInTheDocument()
  })

  it("tells what changed on the Crew", async () => {
    const user = userEvent.setup()
    await renderApp("/projects/p1/crew")
    await twoSteps(user, await member("Ada Lovelace"), "Remove")
    await waitFor(() => expect(within(screen.getByRole("list", { name: "Crew members" })).queryByText("Ada Lovelace")).not.toBeInTheDocument())
    await user.click(screen.getByText("What changed on the Crew"))
    expect(await screen.findByText(/Sam Vik removed Ada Lovelace/)).toBeInTheDocument()
  })
})

// ingerid leads the example project; anaya is its Science Lead, marit its Editor
describe("handing off the lead", () => {
  beforeEach(() => seedExampleProject())
  const open = () => renderApp("/projects/pfas/crew")
  const pending = async () => within(await screen.findByRole("region", { name: "Handoff of the lead" }))
  const ask = (requested_by = "ingerid") => {
    db.leadHandoffs.pfas = { id: 7, project: "pfas", from: "ingerid", to: "tomas", state: "pending", requested_by, requested_at: "2026-11-10T09:00:00Z" }
  }

  it("asks a Crew member, says who has to agree, and can be cancelled", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    await open()
    await user.click(await screen.findByText("Hand the lead to someone else"))
    const form = within(screen.getByRole("form", { name: "Hand off the lead" }))
    await user.click(form.getByRole("button", { name: "Ask them" }))
    expect(form.getByLabelText("Who takes over the lead?")).toHaveAccessibleDescription(/Pick who takes over/)
    await user.click(form.getByLabelText("Who takes over the lead?"))
    expect(screen.queryByRole("option", { name: "Ingerid Solheim" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("option", { name: "Tomas Lind" }))
    await user.click(form.getByRole("button", { name: "Ask them" }))
    const card = await pending()
    expect(card.getByRole("heading", { name: "Tomas Lind is asked to take over the lead from Ingerid Solheim" })).toBeInTheDocument()
    expect(card.getAllByText("Waiting")).toHaveLength(2)
    expect(screen.queryByText("Hand the lead to someone else")).not.toBeInTheDocument()
    await twoSteps(user, card, "Cancel the handoff")
    expect(await screen.findByText("Hand the lead to someone else")).toBeInTheDocument()
  })

  it("moves the lead once both have agreed", async () => {
    const user = userEvent.setup()
    ask()
    actAs("ingerid")
    const { queryClient } = await open()
    let card = await pending()
    expect(card.queryByRole("button", { name: "Take the lead" })).not.toBeInTheDocument()
    await twoSteps(user, card, "Hand over the lead")
    await waitFor(() => expect(card.getByText("Agreed")).toBeInTheDocument())
    expect(card.queryByRole("button", { name: "Hand over the lead" })).not.toBeInTheDocument()
    actAs("tomas")
    await queryClient.invalidateQueries()
    card = await pending()
    await waitFor(() => expect(card.getByRole("button", { name: "Take the lead" })).toBeInTheDocument())
    await twoSteps(user, card, "Take the lead")
    expect(await (await member("Tomas Lind")).findByText("Lead")).toBeInTheDocument()
    expect(screen.queryByRole("region", { name: "Handoff of the lead" })).not.toBeInTheDocument()
  })

  it("lets an Editor and a Science Lead stand in for a lead who cannot answer", async () => {
    const user = userEvent.setup()
    ask()
    db.leadHandoffs.pfas.incoming_accepted_at = "2026-11-10T10:00:00Z"
    actAs("marit")
    const { queryClient } = await open()
    const card = await pending()
    await twoSteps(user, card, "Agree in their place")
    await waitFor(() => expect(card.getByText("Marit Holt")).toBeInTheDocument())
    expect(card.queryByRole("button", { name: "Agree in their place" })).not.toBeInTheDocument()
    actAs("anaya")
    await queryClient.invalidateQueries()
    await waitFor(() => expect(card.getByRole("button", { name: "Agree in their place" })).toBeInTheDocument())
    await twoSteps(user, card, "Agree in their place")
    expect(await (await member("Tomas Lind")).findByText("Lead")).toBeInTheDocument()
  })

  it("tells everyone else who can act", async () => {
    ask()
    actAs("jonas")
    await open()
    const card = await pending()
    expect(card.queryByRole("button")).not.toBeInTheDocument()
    expect(card.getByText(/an Editor and a Science Lead of this Crew can agree in their place, two different people/)).toBeInTheDocument()
    expect(await card.findByText("Ingerid Solheim or Tomas Lind can cancel it.")).toBeInTheDocument()
  })

  it("shows the server's words when a step is refused", async () => {
    const user = userEvent.setup()
    ask()
    actAs("tomas")
    await open()
    const card = await pending()
    await user.click(card.getByRole("button", { name: "Take the lead" }))
    db.participants.pfas = db.participants.pfas.filter((m) => m.actor !== "tomas")
    delete db.leadHandoffs.pfas
    db.leadHandoffs.pfas = { id: 8, project: "pfas", from: "ingerid", to: "jonas", state: "pending", requested_at: "2026-11-11T09:00:00Z" }
    await user.click(card.getByRole("button", { name: "Confirm" }))
    // The button is gone with the handoff it was about; the reason stays
    expect(await screen.findByText(/Only ingerid, who leads now, and jonas, who would lead next, can accept this handoff/)).toBeInTheDocument()
  })

  it("leaves a closed project's Crew to read only", async () => {
    investigations.get("pfas")!.closed = { at: "2026-12-04T10:00:00Z", by: "ingerid" }
    actAs("ingerid")
    await open()
    expect(await screen.findByText(/This project is closed. Its Crew stays here to read/)).toBeInTheDocument()
    expect(await member("Tomas Lind")).toBeDefined()
    expect(screen.queryByRole("button", { name: "Remove" })).not.toBeInTheDocument()
    expect(screen.queryByRole("form")).not.toBeInTheDocument()
  })
})

describe("invitations", () => {
  const invite = async (user: UserEvent, name: string, email = "") => {
    await user.click(await screen.findByText("Invite someone who has never signed in"))
    const form = within(screen.getByRole("form", { name: "Invite someone" }))
    if (name) await user.type(form.getByLabelText("Name"), name)
    if (email) await user.type(form.getByLabelText("Email (optional)"), email)
    await pick(user, form, "Role", "Domain Expert")
    await user.click(form.getByRole("button", { name: "Invite them" }))
    return form
  }

  it("needs a name and says that nobody is written to", async () => {
    const user = userEvent.setup()
    const sent = sentTo("POST", /\/invitations$/)
    await renderApp("/projects/p1/crew")
    const form = await invite(user, "")
    expect(form.getByLabelText("Name")).toHaveAccessibleDescription(/Write the name/)
    expect(form.getByText(/Worklode does not write to them/)).toBeInTheDocument()
    expect(await sent()).toEqual([])
  })

  it("keeps a place, then puts the person on the Crew once they have signed in", async () => {
    const user = userEvent.setup()
    await renderApp("/projects/p1/crew")
    await invite(user, "Robert Berg", "robert@example.org")
    const card = within((await screen.findByText("Robert Berg")).closest("li")!)
    expect(card.getByText(/Domain Expert. Invited by Sam Vik/)).toBeInTheDocument()
    await user.click(card.getByText("They have signed in"))
    await user.click(card.getByRole("button", { name: "Add them to the Crew" }))
    expect(card.getByLabelText("Who are they in Worklode?")).toHaveAccessibleDescription(/Pick the person this invitation was for/)
    await pick(user, card, "Who are they in Worklode?", "Bob")
    await user.click(card.getByRole("button", { name: "Add them to the Crew" }))
    expect((await member("Bob")).getByText("Domain Expert")).toBeInTheDocument()
    expect(screen.queryByText("Robert Berg")).not.toBeInTheDocument()
  })

  it("withdraws an invitation, and refuses the same email twice", async () => {
    const user = userEvent.setup()
    await renderApp("/projects/p1/crew")
    const form = await invite(user, "Robert Berg", "robert@example.org")
    await screen.findByText("Robert Berg")
    await user.type(form.getByLabelText("Name"), "Rob")
    await user.type(form.getByLabelText("Email (optional)"), "robert@example.org")
    await user.click(form.getByRole("button", { name: "Invite them" }))
    expect(await form.findByText(/^robert@example.org is already invited to this project/)).toBeInTheDocument()
    await twoSteps(user, within(screen.getByText("Robert Berg").closest("li")!), "Withdraw the invitation")
    await waitFor(() => expect(screen.queryByText("Robert Berg")).not.toBeInTheDocument())
  })
})
