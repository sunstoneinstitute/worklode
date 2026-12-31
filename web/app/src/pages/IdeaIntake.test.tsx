import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent, { type UserEvent } from "@testing-library/user-event"
import { http, HttpResponse } from "msw"
import { afterEach, describe, expect, it } from "vitest"
import { candidates, decideEditorial, recordFact } from "@/mocks/candidates"
import { db } from "@/mocks/db"
import { server } from "@/mocks/node"
import { PEOPLE, actAs } from "@/mocks/people"
import { renderApp } from "@/test/render"

const MINE = "idea_000000000001" // private, by the signed-in actor
const GATE2 = "idea_000000000002" // by ada, adopted by the signed-in actor, at Gate 2
const NEW = "idea_000000000004" // by tomas, nobody has adopted it
const EDITORIAL = "idea_000000000005" // by tomas, adopted by ingerid, two sign-offs open
const RENT = "WL-6" // its intake task

afterEach(() => {
  server.events.removeAllListeners()
  localStorage.clear()
})

const open = (id: string) => renderApp(`/ideas/${id}/intake`)

/** The "What happens next" card once its title says `title` */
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

async function pick(user: UserEvent, label: string | HTMLElement, option: string) {
  await user.click(typeof label === "string" ? screen.getByLabelText(label) : label)
  await user.click(screen.getByRole("option", { name: option }))
}

function currentStage() {
  return within(screen.getByRole("list", { name: "Stages" })).getAllByRole("listitem").find((s) => s.getAttribute("aria-current") === "step")?.textContent
}

/** Holds back one route's answers until `release` is called */
function holdBack(path: string) {
  let release = () => {}
  const released = new Promise<void>((resolve) => (release = resolve))
  server.use(http.get(path, async () => void (await released)))
  return () => act(async () => release())
}

describe("a private idea", () => {
  it("shows its pitch and Share only, and asks for nothing else", async () => {
    const urls: string[] = []
    server.events.on("request:start", ({ request }) => {
      if (/\/(litmus-tests|pre-research|sources|intake\/.*)$/.test(new URL(request.url).pathname)) urls.push(request.url)
    })
    await open(MINE)
    expect(await screen.findByRole("heading", { level: 1, name: "Glacier retreat explainer" })).toBeInTheDocument()
    expect(screen.getByRole("region", { name: "Pitch" })).toBeInTheDocument()
    expect((await next("Share this idea when it is ready")).getByRole("button", { name: "Share" })).toBeInTheDocument()
    expect(screen.queryByRole("region", { name: "Litmus test" })).not.toBeInTheDocument()
    expect(urls).toEqual([])
  })

  it("becomes an idea someone can adopt once shared", async () => {
    const user = userEvent.setup()
    await open(MINE)
    await user.click(await screen.findByRole("button", { name: "Share" }))
    const dialog = screen.getByRole("dialog")
    expect(dialog).toHaveTextContent("cannot be made private again")
    await user.click(within(dialog).getByRole("button", { name: "Yes" }))
    const shared = await next("Someone has to adopt this idea")
    await waitFor(() => expect(shared.getByRole("heading", { level: 2 })).toHaveFocus())
  })
})

describe("a shared idea before Selection", () => {
  it("keeps the focus on a button whose confirmed act was refused", async () => {
    const user = userEvent.setup()
    server.use(http.post("/api/v1/tasks/:id/assign", () => HttpResponse.json({ error: "somebody else adopted this idea" }, { status: 409 })))
    await open(NEW)
    const card = await next("Someone has to adopt this idea")
    await user.click(card.getByRole("button", { name: "Adopt this idea" }))
    await user.click(card.getByRole("button", { name: "Confirm" }))
    expect(await card.findByRole("alert")).toHaveTextContent("somebody else adopted this idea")
    await act(() => new Promise(requestAnimationFrame))
    expect(card.getByRole("button", { name: "Adopt this idea" })).toHaveFocus()
  })

  it("goes from adopting to Gate 1, Gate 2 and Editorial Evaluation without a reload", async () => {
    const user = userEvent.setup()
    const proposals = sentTo("POST", /\/gate2$/)
    await open(NEW)
    let card = await next("Someone has to adopt this idea")
    expect(currentStage()).toContain("Discovery")
    await user.click(card.getByRole("button", { name: "Adopt this idea" }))
    await user.click(card.getByRole("button", { name: "Confirm" }))

    card = await next("Start Selection")
    await user.click(card.getByRole("button", { name: "Start Selection" }))
    await user.click(card.getByRole("button", { name: "Confirm" }))

    // The litmus test needs a summary before anything is sent
    card = await next("Add the litmus test result")
    expect(currentStage()).toContain("Selection")
    await user.click(card.getByRole("button", { name: "Add the result" }))
    expect(card.getByText("Write what the litmus test said.")).toBeInTheDocument()
    await waitFor(() => expect(card.getByLabelText("What did the test say?")).toHaveFocus())
    await user.type(card.getByLabelText("What did the test say?"), "It matters to every parent.")
    await user.type(card.getByLabelText("Recommendations (optional)"), "- Start with four towns{enter}- Ask for the reports")
    await user.click(card.getByRole("button", { name: "Add the result" }))

    card = await next("Gate 1: is this idea worth a few days of pre-research?")
    // The focus moves to the new state, so it is read out
    await waitFor(() => expect(card.getByRole("heading", { level: 2 })).toHaveFocus())
    const litmus = within(screen.getByRole("region", { name: "Litmus test" }))
    expect(litmus.getByText("It matters to every parent.")).toBeInTheDocument()
    expect(litmus.getByText("Start with four towns")).toBeInTheDocument()

    await user.click(card.getByRole("button", { name: "Record the answer" }))
    expect(card.getByText("Pick one of the answers.")).toBeInTheDocument()
    await user.click(card.getByRole("radio", { name: /^Not sure yet/ }))
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    expect(await card.findByText(/The last answer was “Not sure yet”/)).toBeInTheDocument()
    await user.click(card.getByRole("radio", { name: /^Yes/ }))
    await user.click(card.getByRole("button", { name: "Record the answer" }))

    card = await next("Add what pre-research found")
    await user.type(card.getByLabelText("What did you find?"), "Every town publishes its inspections.")
    await user.click(card.getByRole("button", { name: "Add the findings" }))

    card = await next("Gate 2: is this worth a full project?")
    await user.click(card.getByRole("radio", { name: /^Yes, make it a project/ }))
    // A suggested name and key, the adopter as lead, and nothing guessed about the dates
    expect(card.getByLabelText("Project name")).toHaveValue("Which school buildings have mould?")
    expect(card.getByLabelText("Project key")).toHaveValue("SCHOOL")
    expect(card.getByLabelText("Lead")).toHaveTextContent("Sam Vik")
    await user.click(card.getByRole("button", { name: "Send to Editorial Evaluation" }))
    expect(card.getByText("Set the date of publication.")).toBeInTheDocument()
    await user.type(card.getByLabelText("Internal review done by"), "2027-02-01")
    await user.type(card.getByLabelText("Published by"), "2027-01-01")
    expect(card.getByText("Publication cannot come before the internal review.")).toBeInTheDocument()
    await user.clear(card.getByLabelText("Published by"))
    await user.type(card.getByLabelText("Published by"), "2027-03-01")
    await user.click(card.getByRole("button", { name: "Add a person" }))
    const member = card.getByRole("group", { name: "Crew member 1" })
    await pick(user, within(member).getByLabelText("Person"), "Tomas Lind")
    await pick(user, within(member).getByLabelText("Role"), "Reporter")
    await user.click(card.getByRole("button", { name: "Send to Editorial Evaluation" }))

    expect(await next("An Editor and the Science Lead each decide")).toBeTruthy()
    expect(currentStage()).toContain("Editorial Evaluation")
    expect(await proposals()).toEqual([
      {
        picked: "accept",
        notes: "",
        proposal: {
          key: "SCHOOL",
          name: "Which school buildings have mould?",
          lead: "actor-1",
          crew: [{ actor: "tomas", role: "reporter" }],
          review_due: "2027-02-01",
          publication_due: "2027-03-01",
        },
      },
    ])
    expect(within(screen.getByRole("region", { name: "Project plan" })).getByText("Tomas Lind")).toBeInTheDocument()
  }, 60_000)

  it("tells an approver what adopting costs, and hands the idea to someone else", async () => {
    const user = userEvent.setup()
    actAs("marit")
    await open(NEW)
    const card = await next("Someone has to adopt this idea")
    expect(card.getByText(/not if you adopt it/)).toBeInTheDocument()
    await user.click(card.getByText("Ask someone else to take it on"))
    await user.click(card.getByRole("button", { name: "Give it to them" }))
    expect(card.getByText("Pick who takes the idea on.")).toBeInTheDocument()
    await pick(user, card.getByLabelText("Person"), "Liv Dahl")
    await user.click(card.getByRole("button", { name: "Give it to them" }))
    expect((await next("Liv Dahl starts Selection")).getByText("Only Liv Dahl, who adopted this idea, can do this.")).toBeInTheDocument()
  })

  it("names who can still sign it off from the start, without whoever adopts it", async () => {
    const user = userEvent.setup()
    actAs("marit")
    await open(NEW)
    let card = await next("Someone has to adopt this idea")
    expect(card.getByText("Editor: Marit Holt")).toBeInTheDocument()
    expect(card.getByText("Science Lead: Anaya Rao")).toBeInTheDocument()
    await user.click(card.getByRole("button", { name: "Adopt this idea" }))
    await user.click(card.getByRole("button", { name: "Confirm" }))
    card = await next("Start Selection")
    // She was the only Editor, and it is better known now than after weeks of work
    expect(card.getByText("Editor: nobody")).toBeInTheDocument()
    expect(card.getByText("As it stands, nobody can sign this idea off as an Editor. Ask an administrator to give someone else that role.")).toBeInTheDocument()
  })

  it("says when one person is the only one for both sign-offs", async () => {
    candidates.get("WL-5")!.gates.push({ id: 1, task: "WL-5", group: "gate1", key: "gate1", decided_by: "anaya", decided_at: "2026-10-16T08:00:00Z" })
    PEOPLE.find((p) => p.actor === "marit")!.groups.push("science-leads")
    try {
      await open(NEW)
      const card = await next("Someone has to adopt this idea")
      expect(card.getByText(/Two different people have to sign it off, and only one can/)).toBeInTheDocument()
    } finally {
      PEOPLE.find((p) => p.actor === "marit")!.groups.pop()
    }
  })

  it("lets a person start Selection on a person's pitch at once, which adopts it", async () => {
    const user = userEvent.setup()
    const sent = sentTo("POST", /\/tasks\/WL-5\/assign$/)
    await open(NEW)
    const card = await next("Someone has to adopt this idea")
    await user.click(await card.findByRole("button", { name: "Start Selection" }))
    await user.click(card.getByRole("button", { name: "Confirm" }))
    await next("Add the litmus test result")
    expect(candidates.get("WL-5")!.task.assignee).toBe("actor-1")
    expect(await sent()).toEqual([])
  })

  it("has a person adopt an agent's pitch first", async () => {
    db.ideas.find((i) => i.id === NEW)!.author = "worklode-agent"
    await open(NEW)
    const card = await next("Someone has to adopt this idea")
    expect(await card.findByText("An agent wrote this pitch, so a person has to adopt it before Selection starts.")).toBeInTheDocument()
    expect(card.getByRole("button", { name: "Adopt this idea" })).toBeInTheDocument()
    expect(card.queryByRole("button", { name: "Start Selection" })).not.toBeInTheDocument()
  })

  it.each([["the author", "tomas"], ["whoever adopted it", "liv"]])("lets %s delete an adopted idea until Selection starts", async (_who, actor) => {
    candidates.get("WL-5")!.task.assignee = "liv"
    actAs(actor)
    await open(NEW)
    expect(await screen.findByRole("button", { name: "Delete this idea" })).toBeInTheDocument()
  })

  it("has no Delete once Selection has started", async () => {
    await open(GATE2)
    await next(/^Gate 2/)
    expect(screen.queryByRole("button", { name: "Delete this idea" })).not.toBeInTheDocument()
  })

  it("lets its author delete it, and nobody else", async () => {
    const user = userEvent.setup()
    actAs("tomas")
    const { router } = await open(NEW)
    await user.click(await screen.findByRole("button", { name: "Delete this idea" }))
    await user.click(screen.getByRole("button", { name: "Confirm" }))
    await waitFor(() => expect(router.state.location.pathname).toBe("/ideas"))
    expect(db.ideas.some((i) => i.id === NEW)).toBe(false)
  })

  it("has no Delete for someone who neither wrote nor adopted it", async () => {
    await open(NEW)
    await next("Someone has to adopt this idea")
    expect(screen.queryByRole("button", { name: "Delete this idea" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "Edit pitch" })).not.toBeInTheDocument()
  })
})

describe("Selection", () => {
  it("takes another litmus test after Gate 1 was not answered yes, and asks the gate afresh", async () => {
    const user = userEvent.setup()
    const stations = candidates.get("WL-3")!
    stations.gates = [{ id: 71, task: "WL-3", group: "gate1", key: "gate1", decided_at: null }]
    await open(GATE2)
    let card = await next(/^Gate 1/)
    await user.click(card.getByRole("radio", { name: /^Not sure yet/ }))
    await user.type(card.getByLabelText("Why (optional)"), "Is anyone else on it?")
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    expect(await card.findByText(/The last answer was “Not sure yet”.*Is anyone else on it\?/)).toBeInTheDocument()
    // The question is a new one: nothing of the last answer is filled in
    expect(card.getByRole("radio", { name: /^Not sure yet/ })).not.toBeChecked()
    expect(card.getByLabelText("Why (optional)")).toHaveValue("")
    await waitFor(() => expect(card.getByRole("heading", { level: 2 })).toHaveFocus())

    await user.click(card.getByText("Add another litmus test"))
    await user.type(card.getByLabelText("What did the test say?"), "Nobody else is on it.")
    await user.click(card.getByRole("button", { name: "Add the result" }))
    expect(await within(screen.getByRole("region", { name: "Litmus test" })).findByText("Nobody else is on it.")).toBeInTheDocument()
    card = await next(/^Gate 1/)
    expect(card.getByRole("button", { name: "Record the answer" })).toBeInTheDocument()
  })

  it("takes more pre-research at Gate 2, starting from what is there", async () => {
    const user = userEvent.setup()
    const sent = sentTo("PUT", /\/pre-research$/)
    const before = db.preResearch[GATE2].findings!
    await open(GATE2)
    const card = await next(/^Gate 2/)
    await user.click(await card.findByText("Add to the pre-research"))
    const field = card.getByLabelText("What did you find?")
    expect(field).toHaveValue(before.join("\n"))
    await user.type(field, "{enter}Two more registries answered.")
    await user.click(card.getByRole("button", { name: "Save the findings" }))
    expect(await within(screen.getByRole("region", { name: "Pre-research" })).findByText("Two more registries answered.")).toBeInTheDocument()
    expect(await sent()).toMatchObject([{ findings: [...before, "Two more registries answered."] }])
  })

  it("tells someone who did not adopt the idea who acts, and offers them no act", async () => {
    actAs("jonas")
    await open(GATE2)
    const card = await next("Sam Vik answers Gate 2: is this worth a full project?")
    expect(card.getByText("Only Sam Vik, who adopted this idea, can do this.")).toBeInTheDocument()
    expect(card.queryByRole("radio")).not.toBeInTheDocument()
    expect(card.queryByText("Someone else should take it on")).not.toBeInTheDocument()
  })

  it("asks for the narrower question before it narrows", async () => {
    const user = userEvent.setup()
    const sent = sentTo("POST", /\/gate2$/)
    await open(GATE2)
    const card = await next(/^Gate 2/)
    await user.click(card.getByRole("radio", { name: /narrower question/ }))
    await user.type(card.getByLabelText("Internal review done by"), "2027-02-01")
    await user.type(card.getByLabelText("Published by"), "2027-03-01")
    await user.click(card.getByRole("button", { name: "Send to Editorial Evaluation" }))
    expect(card.getByText("Write the question the project will answer.")).toBeInTheDocument()
    expect(await sent()).toEqual([])
    await user.type(card.getByLabelText("The narrower question"), "Which stations in the Alps closed?")
    await user.click(card.getByRole("button", { name: "Send to Editorial Evaluation" }))
    await next("An Editor and the Science Lead each decide")
    expect(await sent()).toMatchObject([{ picked: "narrow", notes: "Which stations in the Alps closed?" }])
  })

  it("catches a project key that is taken before it is sent", async () => {
    const user = userEvent.setup()
    await open(GATE2)
    const card = await next(/^Gate 2/)
    await user.click(card.getByRole("radio", { name: /^Yes, make it a project/ }))
    await user.clear(card.getByLabelText("Project key"))
    await user.type(card.getByLabelText("Project key"), "wl")
    await user.click(card.getByRole("button", { name: "Send to Editorial Evaluation" }))
    expect(card.getByText("WL is already taken by another project. Pick another key.")).toBeInTheDocument()
  })

  it("parks an idea, which stays answerable, and stops one, which ends it", async () => {
    const user = userEvent.setup()
    await open(GATE2)
    let card = await next(/^Gate 2/)
    await user.click(card.getByRole("radio", { name: /^Not now/ }))
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    expect(await screen.findByText("Sam Vik answered Gate 2: Not now")).toBeInTheDocument()

    card = await next(/^Gate 2/)
    expect(card.getByRole("radio", { name: /^Not now/ })).not.toBeChecked()
    await user.click(card.getByRole("radio", { name: /^No, stop here/ }))
    await user.type(card.getByLabelText("Why (optional)"), "The registry already has a map.")
    await user.click(card.getByRole("button", { name: "Stop this idea for good" }))
    card = await next("Nothing: this idea was stopped")
    expect(card.getByText(/^Sam Vik stopped it at Gate 2, .*:$/)).toBeInTheDocument()
    expect(card.getByText("The registry already has a map.")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "Add source" })).not.toBeInTheDocument()
  })

  it("shows the server's refusal and records nothing", async () => {
    const user = userEvent.setup()
    server.use(http.post("/api/v1/intake/:id/gate2", () => HttpResponse.json({ error: "record what pre-research found first" }, { status: 409 })))
    await open(GATE2)
    const card = await next(/^Gate 2/)
    await user.click(card.getByRole("radio", { name: /^Not now/ }))
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    expect(await card.findByRole("alert")).toHaveTextContent("Record what pre-research found first. Nothing was recorded.")
  })

  it.each([
    ["no answer comes", () => HttpResponse.error()],
    ["the server fails", () => HttpResponse.json({ error: "internal error" }, { status: 500 })],
    ["something in between fails", () => new HttpResponse(null, { status: 502 })],
  ])("says to look first when %s", async (_what, answer) => {
    const user = userEvent.setup()
    server.use(http.post("/api/v1/intake/:id/gate2", answer))
    await open(GATE2)
    const card = await next(/^Gate 2/)
    await user.click(card.getByRole("radio", { name: /^Not now/ }))
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    expect(await card.findByRole("alert")).toHaveTextContent(/^The connection failed. Check above whether it was saved, then try again.$/)
    // The answer stays, and so does the reader's place
    expect(card.getByRole("radio", { name: /^Not now/ })).toBeChecked()
    expect(card.getByRole("button", { name: "Record the answer" })).toHaveFocus()
  })

  it("offers to sign in again without losing what was typed", async () => {
    const user = userEvent.setup()
    server.use(http.post("/api/v1/intake/:id/gate2", () => HttpResponse.json({ error: "unauthorized" }, { status: 401 })))
    await open(GATE2)
    const card = await next(/^Gate 2/)
    await user.click(card.getByRole("radio", { name: /^Not now/ }))
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    const alert = await card.findByRole("alert")
    expect(alert).toHaveTextContent("You are signed out, so nothing was recorded. Sign in again in a new tab, then come back and try again.")
    const link = within(alert).getByRole("link")
    expect(link).toHaveAttribute("href", `/auth/login?next=${encodeURIComponent(location.pathname + location.search)}`)
    expect(link).toHaveAttribute("target", "_blank")
  })

  it("never shows a bare status", async () => {
    const user = userEvent.setup()
    server.use(http.post("/api/v1/intake/:id/gate2", () => new HttpResponse(null, { status: 403, statusText: "Forbidden" })))
    await open(GATE2)
    const card = await next(/^Gate 2/)
    await user.click(card.getByRole("radio", { name: /^Not now/ }))
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    expect(await card.findByRole("alert")).toHaveTextContent(/^The request was refused. Nothing was recorded.$/)
  })
})

describe("Editorial Evaluation", () => {
  const signOff = (role: string) => within(screen.getByRole("region", { name: `${role} sign-off` }))

  it("shows an outdated approval as outdated, with what changed since", async () => {
    await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    const science = signOff("Science Lead")
    expect(science.getByText("Approval outdated")).toBeInTheDocument()
    expect(science.getByText(/Anaya Rao approved/)).toHaveTextContent(/the version of 14 October/)
    expect(science.getByRole("listitem")).toHaveTextContent(/The pitch was edited by Tomas Lind/)
    expect(signOff("Editor").getByText("Only an Editor can decide this.")).toBeInTheDocument()
    expect(signOff("Editor").getByText("Marit Holt can decide it.")).toBeInTheDocument()
    expect(science.getByText("Anaya Rao can decide it.")).toBeInTheDocument()
  })

  it.each([
    ["tomas", "You wrote this idea, so someone else has to decide it."],
    ["ingerid", "You adopted this idea, so someone else has to decide it."],
  ])("tells %s why they cannot decide", async (actor, why) => {
    actAs(actor)
    db.me.groups = ["editors", "science-leads"]
    await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    expect(signOff("Editor").getByText(why)).toBeInTheDocument()
    expect(signOff("Editor").queryByRole("button")).not.toBeInTheDocument()
  })

  it("tells someone who answered a gate before handing the idea over why they cannot decide", async () => {
    candidates.get(RENT)!.gates[0].decided_by = "marit"
    actAs("marit")
    await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    expect(signOff("Editor").getByText("You answered a gate on this idea, so someone else has to decide it.")).toBeInTheDocument()
  })

  it("creates the project once both have approved the same version", async () => {
    const user = userEvent.setup()
    const sent = sentTo("POST", /\/decide$/)
    const version = candidates.get(RENT)!.facts.at(-1)!.revision
    actAs("marit")
    db.me.groups = ["editors", "science-leads"]
    const { queryClient } = await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    await user.click(signOff("Editor").getByRole("button", { name: "Approve this version" }))
    expect(await signOff("Editor").findByText(/Marit Holt approved this version/)).toBeInTheDocument()
    // One person cannot give both
    expect(signOff("Science Lead").getByText("You gave the other approval. Two different people have to decide.")).toBeInTheDocument()

    actAs("anaya")
    await act(() => queryClient.invalidateQueries())
    await user.click(await signOff("Science Lead").findByRole("button", { name: "Approve this version" }))
    const card = await next("This idea is now a project")
    expect(await card.findByRole("link", { name: "Open the project “Who can still afford to rent in Tromsø?”" })).toHaveAttribute("href", "/projects/rent")
    expect(await sent()).toMatchObject([{ verdict: "approve", revision: version }, { verdict: "approve", revision: version }])
    expect(screen.queryByRole("button", { name: "Add source" })).not.toBeInTheDocument()
  })

  it("keeps saying why an approval was refused when somebody else gave it first", async () => {
    const user = userEvent.setup()
    actAs("marit")
    await open(EDITORIAL)
    const card = await next("An Editor and the Science Lead each decide")
    const c = candidates.get(RENT)!
    // Another Editor
    db.me = { ...db.me, id: "anaya", groups: ["editors"] }
    decideEditorial(c, c.approvals.find((a) => a.required_role === "editors" && a.state === "awaiting")!, { verdict: "approve", revision: c.facts.at(-1)!.revision })
    actAs("marit")
    await user.click(signOff("Editor").getByRole("button", { name: "Approve this version" }))
    expect(await signOff("Editor").findByText(/Anaya Rao approved this version/)).toBeInTheDocument()
    expect(card.getByRole("alert")).toHaveTextContent("This approval has already been decided. Nothing was recorded.")
    await waitFor(() => expect(card.getByRole("heading", { level: 2 })).toHaveFocus())
  })

  it("needs a reason to send the idea back, and then shows it to the person who adopted it", async () => {
    const user = userEvent.setup()
    actAs("marit")
    const { queryClient } = await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    const editor = signOff("Editor")
    await user.click(editor.getByRole("button", { name: "Send back to Selection" }))
    expect(editor.getByText("Write the reason first, so the others know what to change.")).toBeInTheDocument()
    await waitFor(() => expect(editor.getByLabelText("Note")).toHaveFocus())
    await user.type(editor.getByLabelText("Note"), "Oslo has the same story.")
    await user.click(editor.getByRole("button", { name: "Send back to Selection" }))
    const theirs = await next("Ingerid Solheim adds the litmus test result")
    await waitFor(() => expect(theirs.getByRole("heading", { level: 2 })).toHaveFocus())
    // The next move is theirs too: whoever sent it back can also end it
    expect(theirs.getByText("End this idea instead")).toBeInTheDocument()

    actAs("ingerid")
    await act(() => queryClient.invalidateQueries())
    const card = await next("Add the litmus test result")
    expect(card.getByText(/Marit Holt \(Editor\) sent this idea back/)).toBeInTheDocument()
    expect(card.getByText("Oslo has the same story.")).toBeInTheDocument()
    // What the first round found stays to read, and says that this round needs its own
    expect(within(screen.getByRole("region", { name: "Litmus test" })).getByText("From an earlier round")).toBeInTheDocument()
    expect(within(screen.getByRole("region", { name: "Pre-research" })).getByText("From an earlier round")).toBeInTheDocument()

    await user.click(card.getByText("End this idea instead"))
    await user.click(card.getByRole("button", { name: "End this idea for good" }))
    expect(card.getByText("Write why the idea ends here.")).toBeInTheDocument()
    await user.type(card.getByLabelText("Why does it end here?"), "We agree.")
    await user.click(card.getByRole("button", { name: "End this idea for good" }))
    const ended = await next("Nothing: this idea was stopped")
    expect(ended.getByText(/^Ingerid Solheim ended it after Editorial Evaluation sent it back, .*:$/)).toBeInTheDocument()
    expect(ended.getByText("We agree.")).toBeInTheDocument()
    expect(screen.getByText("Ingerid Solheim ended the idea")).toBeInTheDocument()
  })

  it("lets the role that sent the idea back end it", async () => {
    const user = userEvent.setup()
    const rent = candidates.get(RENT)!
    actAs("marit")
    decideEditorial(rent, rent.approvals.find((a) => a.lane === "editorial/editor" && a.state === "awaiting")!, { verdict: "reject", note: "Too wide.", revision: rent.facts.at(-1)!.revision })
    await open(EDITORIAL)
    const card = await next("Ingerid Solheim adds the litmus test result")
    await user.click(card.getByText("End this idea instead"))
    await user.type(card.getByLabelText("Why does it end here?"), "Oslo has the same story.")
    await user.click(card.getByRole("button", { name: "End this idea for good" }))
    const ended = await next("Nothing: this idea was stopped")
    expect(ended.getByText(/^Marit Holt ended it after Editorial Evaluation sent it back/)).toBeInTheDocument()
    await waitFor(() => expect(ended.getByRole("heading", { level: 2 })).toHaveFocus())
  })

  it("marks a new litmus test as this round's and folds the earlier one away", async () => {
    const user = userEvent.setup()
    const rent = candidates.get(RENT)!
    actAs("marit")
    decideEditorial(rent, rent.approvals.find((a) => a.lane === "editorial/editor" && a.state === "awaiting")!, { verdict: "reject", note: "Too wide.", revision: rent.facts.at(-1)!.revision })
    actAs("ingerid")
    await open(EDITORIAL)
    const card = await next("Add the litmus test result")
    await user.type(card.getByLabelText("What did the test say?"), "One city is enough.")
    await user.click(card.getByRole("button", { name: "Add the result" }))
    await next(/^Gate 1/)
    const litmus = within(screen.getByRole("region", { name: "Litmus test" }))
    expect(litmus.getByText("One city is enough.").closest("article")).not.toHaveTextContent("From an earlier round")
    expect(litmus.getByText(/Relevant to everyone who rents/).closest("article")).toHaveTextContent("From an earlier round")
    expect(litmus.getByText(/Relevant to everyone who rents/).closest("details")).not.toBeNull()
  })

  it("records nothing on a version that changed meanwhile, shows the change, and waits until it is read", async () => {
    const user = userEvent.setup()
    actAs("marit")
    const sent = sentTo("POST", /\/decide$/)
    await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    const editor = signOff("Editor")
    await user.type(editor.getByLabelText("Note"), "Strong pitch.")
    recordFact(candidates.get(RENT)!, "document.registered", "ingerid", "2026-10-17T08:00:00Z")
    await user.click(editor.getByRole("button", { name: "Approve this version" }))

    expect(await screen.findByText("The dossier changed while you had it open. Read the changes before you decide.")).toBeInTheDocument()
    expect(editor.getByRole("alert")).toHaveTextContent("Nothing was recorded.")
    expect(screen.getAllByText(/A source was added/)[0]).toBeInTheDocument()
    expect(editor.getByRole("button", { name: "Approve this version" })).toBeDisabled()
    // What was typed stays
    expect(editor.getByLabelText("Note")).toHaveValue("Strong pitch.")

    await user.click(screen.getByRole("button", { name: "I have read the changes" }))
    await user.click(editor.getByRole("button", { name: "Approve this version" }))
    expect(await editor.findByText(/Marit Holt approved this version/)).toBeInTheDocument()
    const [first, second] = (await sent()) as { revision: string }[]
    expect(second.revision).toBe(candidates.get(RENT)!.facts.at(-1)!.revision)
    expect(first.revision).not.toBe(second.revision)
  })

  it("takes no decision while the changed dossier is not on screen yet", async () => {
    const user = userEvent.setup()
    actAs("marit")
    const { queryClient } = await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    const editor = signOff("Editor")
    await waitFor(() => expect(editor.getByRole("button", { name: "Approve this version" })).toBeEnabled())

    db.ideas.find((i) => i.id === EDITORIAL)!.body = "Rents fell last year after all."
    db.litmusTests[EDITORIAL].unshift({ id: "2", date: "2026-10-17", summary: "It no longer fits.", recommendations: [], round: 1 })
    recordFact(candidates.get(RENT)!, "idea.updated", "tomas", "2026-10-17T08:00:00Z")
    const release = holdBack(`/api/v1/ideas/${EDITORIAL}/litmus-tests`)
    // Only where the idea stands is read again
    await act(() => queryClient.invalidateQueries({ queryKey: ["ideas", "intake"] }))

    // The pitch comes with the version itself; the rest is asked for again
    expect(await within(screen.getByRole("region", { name: "Pitch" })).findByText("Rents fell last year after all.")).toBeInTheDocument()
    expect(screen.getByText("The dossier changed while you had it open. The new version is loading.")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "I have read the changes" })).not.toBeInTheDocument()
    expect(editor.getByRole("button", { name: "Approve this version" })).toBeDisabled()
    await release()
    expect(await screen.findByText("It no longer fits.")).toBeInTheDocument()
    await user.click(await screen.findByRole("button", { name: "I have read the changes" }))
    expect(screen.getByText(/Any change to the pitch, the findings/)).toHaveFocus()
    expect(editor.getByRole("button", { name: "Approve this version" })).toBeEnabled()
  })

  it("takes no decision on a dossier that could not be read in full", async () => {
    actAs("marit")
    server.use(http.get(`/api/v1/ideas/${EDITORIAL}/pre-research`, () => HttpResponse.json({ error: "internal error" }, { status: 500 })))
    await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    expect(await signOff("Editor").findByText("A part of the dossier could not be read. Reload the page, then decide.")).toBeInTheDocument()
    expect(signOff("Editor").getByRole("button", { name: "Approve this version" })).toBeDisabled()
  })

  it("lets the server refuse when it does not say which roles the reader has", async () => {
    const user = userEvent.setup()
    actAs("jonas")
    delete db.me.groups
    await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    await user.click(signOff("Editor").getByRole("button", { name: "Approve this version" }))
    expect(await signOff("Editor").findByRole("alert")).toHaveTextContent("Deciding this approval needs a role you do not hold. Nothing was recorded.")
  })

  it("changes the project plan, which outdates the approvals", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    await user.click(screen.getByRole("button", { name: "Change the plan" }))
    await user.clear(screen.getByLabelText("Project key"))
    await user.type(screen.getByLabelText("Project key"), "TROMSO")
    await user.click(screen.getByRole("button", { name: "Save the plan" }))
    expect(await screen.findByText("(TROMSO)")).toBeInTheDocument()
    await waitFor(() => expect(within(screen.getByRole("region", { name: "Science Lead sign-off" })).getByText(/project plan was changed/)).toBeInTheDocument())
  })
})

describe("the dossier", () => {
  it("adds a source once it has a title or a link, and nothing before", async () => {
    const user = userEvent.setup()
    const sent = sentTo("POST", /\/sources$/)
    const facts = candidates.get("WL-3")!.facts.length
    await open(GATE2)
    await user.click(await screen.findByRole("button", { name: "Add source" }))
    const form = within(screen.getByRole("form", { name: "Add a source" }))
    expect(form.getByLabelText("Title")).toHaveFocus()
    await user.click(form.getByRole("button", { name: "Add the source" }))
    expect(form.getByLabelText("Title")).toHaveAccessibleDescription(/Give this source a title or an address\./)
    await user.type(form.getByLabelText("Link"), "nve.no")
    await user.click(form.getByRole("button", { name: "Add the source" }))
    expect(form.getByLabelText("Link")).toHaveAccessibleDescription(/Paste the whole address, starting with https/)
    expect(await sent()).toEqual([])
    expect(candidates.get("WL-3")!.facts).toHaveLength(facts)

    await user.clear(form.getByLabelText("Link"))
    await user.type(form.getByLabelText("Link"), "https://nve.no/stations")
    await user.type(form.getByLabelText("Title"), "Station register")
    await user.click(form.getByRole("button", { name: "Add the source" }))
    expect(await screen.findByRole("link", { name: "Station register" })).toHaveAttribute("href", "https://nve.no/stations")
    expect(db.documents.at(-1)).toMatchObject({ category: "sources", idea: GATE2, name: "Station register" })
    await waitFor(() => expect(screen.queryByRole("form", { name: "Add a source" })).not.toBeInTheDocument())
    await waitFor(() => expect(screen.getByRole("button", { name: "Add source" })).toHaveFocus())
  })

  it("says that both approvals are asked for again before a source is added while they are open", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    const sent = sentTo("POST", /\/sources$/)
    await open(EDITORIAL)
    await user.click(await screen.findByRole("button", { name: "Add source" }))
    const form = within(screen.getByRole("form", { name: "Add a source" }))
    expect(form.getByRole("button", { name: /^Add the source/ })).toHaveAttribute("aria-disabled", "true")
    await user.type(form.getByLabelText("Link"), "https://ssb.no/rents")
    await user.click(form.getByRole("button", { name: "Add the source" }))
    expect(form.getByText("Add this source and ask for both approvals again?")).toBeInTheDocument()
    expect(await sent()).toEqual([])
    await user.click(form.getByRole("button", { name: "Confirm" }))
    expect(await screen.findByRole("link", { name: "https://ssb.no/rents" })).toBeInTheDocument()
    // As typed: the server gives it its address for a title
    expect(await sent()).toMatchObject([{ name: "", url: "https://ssb.no/rents" }])
  })

  it.each([
    ["while nobody is deciding", GATE2, "actor-1"],
    ["while the sign-offs are open", EDITORIAL, "ingerid"],
  ])("shows what the server says about a source beside its title, once, %s", async (_, idea, actor) => {
    const user = userEvent.setup()
    actAs(actor)
    server.use(http.post("/api/v1/ideas/:id/sources", () => HttpResponse.json({ error: "Give this source a title or an address." }, { status: 422 })))
    await open(idea)
    await user.click(await screen.findByRole("button", { name: "Add source" }))
    const form = within(screen.getByRole("form", { name: "Add a source" }))
    await user.type(form.getByLabelText("Title"), "Register")
    await user.click(form.getByRole("button", { name: "Add the source" }))
    if (idea === EDITORIAL) await user.click(form.getByRole("button", { name: "Confirm" }))
    await waitFor(() => expect(form.getByLabelText("Title")).toHaveAccessibleDescription(/Give this source a title or an address\./))
    expect(form.getAllByText(/Give this source a title/)).toHaveLength(1)
    expect(form.getByLabelText("Title")).toHaveValue("Register")
    expect(document.activeElement).not.toBe(document.body)
  })

  it.each([
    ["while nobody is deciding", GATE2],
    ["while the sign-offs are open", EDITORIAL],
  ])("lets anybody add a source %s", async (_, idea) => {
    const user = userEvent.setup()
    actAs("jonas")
    await open(idea)
    await user.click(await screen.findByRole("button", { name: "Add source" }))
    const form = within(screen.getByRole("form", { name: "Add a source" }))
    await user.type(form.getByLabelText("Title"), "Station register")
    await user.click(form.getByRole("button", { name: "Add the source" }))
    if (idea === EDITORIAL) await user.click(form.getByRole("button", { name: "Confirm" }))
    expect((await screen.findAllByText("Station register")).length).toBeGreaterThan(0)
    expect(db.documents.at(-1)).toMatchObject({ category: "sources", idea, name: "Station register" })
  })

  it("shows the newest litmus test, and earlier ones folded away", async () => {
    await open(GATE2)
    const litmus = within(await screen.findByRole("region", { name: "Litmus test" }))
    expect(await litmus.findByRole("article", { name: "Litmus test of 12 October" })).toHaveTextContent("Strong fit once narrowed to one region.")
    expect(litmus.getByText("Too broad as pitched.").closest("details")).not.toHaveAttribute("open")
    // Both belong to the round that still runs
    expect(screen.queryByText("From an earlier round")).not.toBeInTheDocument()
  })

  it("edits the pitch in a side panel for its author", async () => {
    const user = userEvent.setup()
    actAs("tomas")
    await open(NEW)
    await user.click(await screen.findByRole("button", { name: "Edit pitch" }))
    const title = within(screen.getByRole("dialog")).getByLabelText("Title")
    await user.clear(title)
    await user.type(title, "Mould in schools")
    await user.click(screen.getByRole("button", { name: "Save" }))
    expect(await screen.findByRole("heading", { level: 1, name: "Mould in schools" })).toBeInTheDocument()
  })

  it("renders Not Found for an idea the caller cannot see", async () => {
    await open("idea_000000000003")
    expect(await screen.findByText(/not found/i)).toBeInTheDocument()
  })

  it("is where an idea's title links from the Ideas list", async () => {
    await renderApp("/ideas")
    expect(await screen.findByRole("link", { name: "Map every weather station" })).toHaveAttribute("href", `/ideas/${GATE2}/intake`)
  })
})
