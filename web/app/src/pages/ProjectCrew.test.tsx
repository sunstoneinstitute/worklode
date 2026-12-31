import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent, { type UserEvent } from "@testing-library/user-event"
import { http, HttpResponse } from "msw"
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

  it("keeps saying why a removal was refused when the person has already left", async () => {
    const user = userEvent.setup()
    await renderApp("/projects/p1/crew")
    const ada = await member("Ada Lovelace")
    db.participants.p1 = db.participants.p1.filter((m) => m.actor !== "ada")
    await twoSteps(user, ada, "Remove")
    await waitFor(() => expect(within(screen.getByRole("list", { name: "Crew members" })).queryByText("Ada Lovelace")).not.toBeInTheDocument())
    expect(within(screen.getByRole("region", { name: /Who is on it/ })).getByRole("alert")).toHaveTextContent(
      "Ada Lovelace is not on this project's Crew; somebody may have removed them already. Nothing was recorded.",
    )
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

  it("says what to do when the next lead has left the Crew, and refuses to hand over to them", async () => {
    const user = userEvent.setup()
    ask()
    db.leadHandoffs.pfas.incoming_accepted_at = "2026-11-10T10:00:00Z"
    actAs("ingerid")
    const { queryClient } = await open()
    const card = await pending()
    await user.click(card.getByRole("button", { name: "Hand over the lead" }))
    db.participants.pfas = db.participants.pfas.filter((m) => m.actor !== "tomas")
    await user.click(card.getByRole("button", { name: "Confirm" }))
    const says = "Tomas Lind is not on this project's Crew; somebody may have removed them already. Cancel this handoff and start a new one. Nothing was recorded."
    expect(await screen.findByText(says)).toBeInTheDocument()
    await act(() => queryClient.invalidateQueries())
    expect(await card.findByText(/^Tomas Lind is not on this Crew any more, so the lead cannot go to them\./)).toBeInTheDocument()
    await waitFor(() => expect(card.queryByRole("button", { name: "Hand over the lead" })).not.toBeInTheDocument())
    await twoSteps(user, card, "Cancel the handoff")
    expect(await screen.findByText("Hand the lead to someone else")).toBeInTheDocument()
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
    // The button goes with the handoff it was about. The reason moves from beside it to the place that keeps it
    await waitFor(() => {
      expect(card.queryByRole("button", { name: "Confirm" })).not.toBeInTheDocument()
      expect(screen.getByText(/This handoff is over and another one is under way/)).toBeInTheDocument()
    })
  })

  it("offers the way to sign in when the session has ended, and the same button works afterwards", async () => {
    const user = userEvent.setup()
    ask()
    actAs("ingerid")
    await open()
    const card = await pending()
    server.use(http.all("/api/v1/*", () => HttpResponse.json({ error: "unauthorized" }, { status: 401 })))
    await twoSteps(user, card, "Hand over the lead")
    const said = await card.findByRole("alert")
    expect(said).toHaveTextContent("Your session has ended, so nothing was recorded. Sign in (opens in a new tab), then try again here.")
    expect(within(said).getByRole("link", { name: "Sign in" })).toHaveAttribute("target", "_blank")
    // Back from the tab where the reader signed in
    server.resetHandlers()
    document.dispatchEvent(new Event("visibilitychange"))
    await waitFor(() => expect(said).toHaveTextContent("You are signed in again, so you can try again here."))
    await twoSteps(user, card, "Hand over the lead")
    expect(await card.findByText("Agreed")).toBeInTheDocument()
  })

  it("says why when somebody who is not on the Crew any more asks for it", async () => {
    const user = userEvent.setup()
    actAs("tomas")
    await open()
    await user.click(await screen.findByText("Hand the lead to someone else"))
    const form = within(screen.getByRole("form", { name: "Hand off the lead" }))
    await pick(user, form, "Who takes over the lead?", "Jonas Berg")
    db.participants.pfas = db.participants.pfas.filter((m) => m.actor !== "tomas")
    await user.click(form.getByRole("button", { name: "Ask them" }))
    // The page then shows the Crew to read only; the reason stays
    await waitFor(() => expect(screen.queryByText("Hand the lead to someone else")).not.toBeInTheDocument())
    expect(screen.getByText(/Only somebody on this project's Crew can change it; ask one of them to add you\./)).toBeInTheDocument()
    expect(db.leadHandoffs.pfas).toBeUndefined()
  })

  it("lets nobody stand in whose login does not carry the role their Crew entry names", async () => {
    ask()
    actAs("marit")
    db.me.groups = []
    await open()
    const card = await pending()
    expect(card.getByText(/an Editor and a Science Lead of this Crew can agree in their place/)).toBeInTheDocument()
    expect(card.queryByRole("button", { name: "Agree in their place" })).not.toBeInTheDocument()
  })

  it("asks again before it cancels a handoff that took the place of the one read", async () => {
    const user = userEvent.setup()
    ask()
    actAs("ingerid")
    const { queryClient } = await open()
    const card = await pending()
    await user.click(card.getByRole("button", { name: "Cancel the handoff" }))
    db.leadHandoffs.pfas = { ...db.leadHandoffs.pfas, id: 8, to: "jonas", requested_at: "2026-11-11T09:00:00Z" }
    await act(() => queryClient.invalidateQueries())
    expect(await card.findByRole("heading", { name: "Jonas Berg is asked to take over the lead from Ingerid Solheim" })).toBeInTheDocument()
    expect(card.queryByRole("button", { name: "Confirm" })).not.toBeInTheDocument()
    expect(card.getByRole("button", { name: "Cancel the handoff" })).toBeInTheDocument()
  })

  it("leaves a closed project's Crew to read only", async () => {
    investigations.get("pfas")!.closed = { at: "2026-12-04T10:00:00Z", by: "ingerid" }
    actAs("ingerid")
    await open()
    expect(await screen.findByText(/This project is closed. Its Crew stays here to read/)).toBeInTheDocument()
    expect(await member("Tomas Lind")).toBeDefined()
    expect(screen.queryByRole("button", { name: "Remove" })).not.toBeInTheDocument()
    expect(screen.queryByRole("form")).not.toBeInTheDocument()
    expect(screen.queryByText(/Invite someone|Add someone|Hand the lead/)).not.toBeInTheDocument()
  })
})

describe("invitations", () => {
  const invite = async (user: UserEvent, name: string, email = "") => {
    await user.click(await screen.findByText("Invite someone who has never signed in"))
    const form = within(screen.getByRole("form", { name: "Invite someone" }))
    if (name) await user.type(form.getByLabelText("Name"), name)
    if (email) await user.type(form.getByLabelText("Email"), email)
    await pick(user, form, "Role", "Domain Expert")
    await user.click(form.getByRole("button", { name: "Invite them" }))
    return form
  }

  it("keeps the name that was being written when the project is closed meanwhile", async () => {
    const user = userEvent.setup()
    seedExampleProject()
    actAs("ingerid")
    const { queryClient } = await renderApp("/projects/pfas/crew")
    await user.click(await screen.findByText("Invite someone who has never signed in"))
    await user.type(within(screen.getByRole("form", { name: "Invite someone" })).getByLabelText("Name"), "Kari Lie")
    investigations.get("pfas")!.closed = { at: "2026-12-04T10:00:00Z", by: "ingerid" }
    await act(() => queryClient.invalidateQueries())
    expect(await screen.findByRole("region", { name: "What you wrote under “Invite someone”" })).toHaveTextContent("Kari Lie")
    expect(screen.queryByRole("form", { name: "Invite someone" })).not.toBeInTheDocument()
  })

  it("needs a name and says that nobody is written to", async () => {
    const user = userEvent.setup()
    const sent = sentTo("POST", /\/invitations$/)
    await renderApp("/projects/p1/crew")
    const form = await invite(user, "")
    expect(form.getByLabelText("Name")).toHaveAccessibleDescription(/Write the name/)
    expect(form.getByLabelText("Email")).toHaveAccessibleDescription(/For someone who only helps, add a contributor from outside/)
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
    expect(card.getByLabelText("Who are they in Worklode?")).toHaveAccessibleDescription(/Pick who Robert Berg is/)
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
    await user.type(form.getByLabelText("Email"), "robert@example.org")
    await user.click(form.getByRole("button", { name: "Invite them" }))
    expect(await form.findByText(/^robert@example.org is already invited to this project/)).toBeInTheDocument()
    await twoSteps(user, within(screen.getByText("Robert Berg").closest("li")!), "Withdraw the invitation")
    await waitFor(() => expect(screen.queryByText("Robert Berg")).not.toBeInTheDocument())
  })
})

describe("contributors from outside", () => {
  const outside = () => within(screen.getByRole("region", { name: /Contributors from outside/ }))
  const add = async (user: UserEvent, name: string) => {
    await user.click(await screen.findByText("Add someone from outside"))
    const form = within(screen.getByRole("form", { name: "Add a contributor from outside" }))
    if (name) await user.type(form.getByLabelText("Name"), name)
    await user.click(form.getByRole("button", { name: "Add them" }))
    return form
  }

  it("takes a name only, keeps them apart from invitations, and removes them again", async () => {
    const user = userEvent.setup()
    const sent = sentTo("POST", /\/invitations$/)
    await renderApp("/projects/p1/crew")
    const form = await add(user, "")
    expect(form.getByLabelText("Name")).toHaveAccessibleDescription("Write the name of the person who helps.")
    expect(form.queryByLabelText("Email")).not.toBeInTheDocument()
    await user.type(form.getByLabelText("Name"), "Kari Moen")
    await pick(user, form, "Role", "Domain Expert")
    await user.click(form.getByRole("button", { name: "Add them" }))
    await waitFor(() => expect(outside().getByText("Kari Moen")).toBeInTheDocument())
    expect(await sent()).toEqual([{ display_name: "Kari Moen", email: "", role: "domain-expert" }])
    expect(outside().getByText(/^Domain Expert. Added by Sam Vik/)).toBeInTheDocument()
    expect(within(screen.getByRole("region", { name: /Invited, not signed in yet/ })).queryByText("Kari Moen")).not.toBeInTheDocument()
    await user.click(outside().getByRole("button", { name: "Remove" }))
    expect(outside().getByText(/^Remove Kari Moen from the project/)).toBeInTheDocument()
    await user.click(outside().getByRole("button", { name: "Confirm" }))
    await waitFor(() => expect(outside().queryByText("Kari Moen")).not.toBeInTheDocument())
  })

  it("names people who had tasks and are not on the Crew", async () => {
    db.tasks[1].assignee = "bob"
    await renderApp("/projects/p1/crew")
    expect(await screen.findByText("Bob (1 task). They had tasks in this project and are not on its Crew.")).toBeInTheDocument()
  })
})

// ingerid leads the example project; anaya, tomas, marit and jonas are on its Crew
describe("the Crew of an investigation", () => {
  beforeEach(() => seedExampleProject())
  const open = () => renderApp("/projects/pfas/crew")

  it("shows who the deputy is, and lets only the lead choose one", async () => {
    const user = userEvent.setup()
    const sent = sentTo("POST", /\/participants$/)
    actAs("ingerid")
    const { queryClient } = await open()
    const form = within(await screen.findByRole("form", { name: "Add someone to the Crew" }))
    const DEPUTY = "They are the lead's deputy, and can do everything the lead can"
    await pick(user, form, "Person", "Anaya Rao")
    await user.click(form.getByLabelText(DEPUTY))
    await user.click(form.getByRole("button", { name: "Add this role" }))
    const anaya = await member("Anaya Rao")
    expect(await anaya.findByText("Deputy")).toBeInTheDocument()
    expect(anaya.queryByText(/acting/i)).not.toBeInTheDocument()
    expect(await sent()).toEqual([{ actor: "anaya", role: "member", lead: false, deputy: true }])
    expect(screen.getByText(/^Anaya Rao is the deputy, and can do everything Ingerid Solheim can/)).toBeInTheDocument()
    // One deputy at a time
    expect(form.queryByLabelText(DEPUTY)).not.toBeInTheDocument()

    actAs("marit")
    await queryClient.invalidateQueries()
    await waitFor(() => expect(anaya.queryByRole("button", { name: "Remove" })).not.toBeInTheDocument())
    expect((await member("Tomas Lind")).getByRole("button", { name: "Remove" })).toBeInTheDocument()
  })

  it("offers no change to someone who is not on it", async () => {
    db.participants.pfas = db.participants.pfas.filter((m) => m.actor !== "marit")
    actAs("marit")
    await open()
    expect(await screen.findByText("Only the people on this Crew change it. Ask Ingerid Solheim to add you.")).toBeInTheDocument()
    expect(screen.queryByRole("form")).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "Remove" })).not.toBeInTheDocument()
    expect(screen.queryByText(/Invite someone|Add someone|Hand the lead/)).not.toBeInTheDocument()
  })
})
