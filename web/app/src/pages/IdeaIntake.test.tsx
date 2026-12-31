import { act, screen, waitFor, within } from "@testing-library/react"
import { QueryObserver } from "@tanstack/react-query"
import userEvent, { type UserEvent } from "@testing-library/user-event"
import { getResponse, http, HttpResponse } from "msw"
import { afterEach, describe, expect, it } from "vitest"
import { handlers } from "@/mocks/all"
import { decisionSha } from "@/mocks/as-read"
import { assign, candidates, closeCandidate, decideAsRead, decideEditorial, parkCandidate, recordFact, recordLitmus, startSelection } from "@/mocks/candidates"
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

/** The card of one of the two sign-offs */
const signOff = (role: string) => within(screen.getByRole("region", { name: `${role} sign-off` }))

/** The bodies sent to one route */
function sentTo(method: string, path: RegExp) {
  const bodies: Promise<unknown>[] = []
  server.events.on("request:start", ({ request }) => {
    if (request.method === method && path.test(new URL(request.url).pathname)) bodies.push(request.clone().text().then((body) => body && JSON.parse(body)))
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

/** Long enough for a focus move that waits for the page to be drawn */
const frames = () => act(() => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(resolve)))))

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

  it("opens each idea on its pitch, with no form left open from the one before", async () => {
    const user = userEvent.setup()
    db.ideas.push({ ...db.ideas.find((i) => i.id === MINE)!, id: "idea_000000000009", title: "Another of mine" })
    const { router, queryClient } = await renderApp(`/ideas/${MINE}/intake`)
    queryClient.setQueryData(["ideas", "detail", "idea_000000000009"], db.ideas.at(-1))
    await user.click(await screen.findByRole("button", { name: "Edit pitch" }))
    await user.type(within(await screen.findByRole("dialog", { name: "Edit idea" })).getByLabelText("Idea"), "Meant for the first")
    await act(() => router.navigate({ to: "/ideas/$ideaId/intake", params: { ideaId: "idea_000000000009" }, ignoreBlocker: true }))
    expect(await screen.findByRole("heading", { name: "Another of mine" })).toBeInTheDocument()
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    expect(screen.queryByDisplayValue(/Meant for the first/)).not.toBeInTheDocument()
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
    expect(await card.findByRole("alert")).toHaveTextContent("Somebody else adopted this idea.")
    await act(() => new Promise(requestAnimationFrame))
    expect(card.getByRole("button", { name: "Adopt this idea" })).toHaveFocus()
  })

  /** The new idea at Gate 1, adopted by the signed-in person */
  function atGate1() {
    const c = candidates.get("WL-5")!
    assign(c, "actor-1")
    startSelection(c)
    recordLitmus(c, { date: "2026-10-20", summary: "It matters to every parent." })
  }

  it("leaves the focus with somebody who already writes in the next step", async () => {
    const user = userEvent.setup()
    atGate1()
    const { queryClient } = await open(NEW)
    // Other pages were open before: an act reads what they show again too
    await queryClient.fetchQuery({ queryKey: ["projects"], queryFn: () => fetch("/api/v1/projects").then((r) => r.json()) })
    await queryClient.fetchQuery({ queryKey: ["tasks"], queryFn: () => fetch("/api/v1/tasks").then((r) => r.json()) })
    new QueryObserver(queryClient, { queryKey: ["projects"] }).subscribe(() => {})
    new QueryObserver(queryClient, { queryKey: ["tasks"] }).subscribe(() => {})
    const releases = ["/api/v1/projects", "/api/v1/tasks"].map(holdBack)
    let card = await next(/^Gate 1/)
    await user.click(card.getByRole("radio", { name: /^Yes/ }))
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    card = await next("Add what pre-research found")
    const found = card.getByLabelText("What did you find?")
    await user.type(found, "Every town")
    for (const release of releases) await release()
    await waitFor(() => expect(queryClient.isMutating()).toBe(0))
    await frames()
    expect(found).toHaveFocus()
    await user.keyboard(" publishes its inspections.")
    expect(found).toHaveValue("Every town publishes its inspections.")
  })

  it("moves the focus to the new state when nobody moved it meanwhile", async () => {
    const user = userEvent.setup()
    atGate1()
    await open(NEW)
    const card = await next(/^Gate 1/)
    await user.click(card.getByRole("radio", { name: /^Not sure yet/ }))
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    await waitFor(() => expect(card.getByRole("heading", { level: 2 })).toHaveFocus())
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

  it("says once why it could not be deleted, beside the button", async () => {
    const user = userEvent.setup()
    actAs("tomas")
    server.use(http.delete("/api/v1/ideas/:id", () => HttpResponse.json({ error: "Selection of this idea has started" }, { status: 409 })))
    await open(NEW)
    await user.click(await screen.findByRole("button", { name: "Delete this idea" }))
    await user.click(screen.getByRole("button", { name: "Confirm" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("Selection of this idea has started.")
    expect(screen.getAllByText(/Selection of this idea has started/)).toHaveLength(1)
    expect(screen.queryByText("Couldn't delete the idea")).not.toBeInTheDocument()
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
    // Saved, the form is closed and empty for the next one
    await waitFor(() => expect(card.getByLabelText("What did the test say?")).not.toBeVisible())
    expect(card.getByLabelText("What did the test say?")).toHaveValue("")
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

  it("keeps findings being written while the dossier changes, and says when the list under them did", async () => {
    const user = userEvent.setup()
    const { queryClient } = await open(GATE2)
    const card = await next(/^Gate 2/)
    await user.click(await card.findByText("Add to the pre-research"))
    const field = card.getByLabelText("What did you find?")
    await user.type(field, "{enter}Two more registries answered.")
    const written = (field as HTMLTextAreaElement).value

    // Somebody adds a source: a new version, whose findings are read anew
    recordFact(candidates.get("WL-3")!, "idea.document_added", "ada")
    const release = holdBack("/api/v1/ideas/:id/pre-research")
    act(() => void queryClient.invalidateQueries())
    expect(await card.findByText("The findings are being read again. You can save once they are on screen.")).toBeInTheDocument()
    expect(card.getByRole("button", { name: "Save the findings" })).toBeDisabled()
    expect(field).toHaveValue(written)
    await release()
    await waitFor(() => expect(card.getByRole("button", { name: "Save the findings" })).toBeEnabled())
    expect(field).toHaveFocus()
    expect(card.queryByText(/changed while you were writing/)).not.toBeInTheDocument()

    db.preResearch[GATE2].findings = ["The registries were merged in May."]
    recordFact(candidates.get("WL-3")!, "idea.finding_recorded", "ada")
    await act(() => queryClient.invalidateQueries())
    expect(await card.findByText("The findings were changed while you were writing. The new list is below, under Pre-research. Saving yours replaces it.")).toBeInTheDocument()
    expect(field).toHaveValue(written)
    await user.click(card.getByRole("button", { name: "Start from the new list instead" }))
    expect(card.getByLabelText("What did you find?")).toHaveValue("The registries were merged in May.")
    expect(card.getByLabelText("What did you find?")).toHaveFocus()
    expect(card.queryByText(/changed while you were writing/)).not.toBeInTheDocument()
  })

  it("keeps the words of a form whose step somebody else has taken", async () => {
    const user = userEvent.setup()
    const stations = candidates.get("WL-3")!
    stations.gates = [{ id: 71, task: "WL-3", group: "gate1", key: "gate1", decided_at: null }]
    stations.litmusRound = 0
    const { queryClient } = await open(GATE2)
    const card = await next("Add the litmus test result")
    await user.type(card.getByLabelText("What did the test say?"), "It matters to everybody downstream.")
    // An agent of the same person was faster
    recordLitmus(stations, { summary: "Relevant.", date: "2026-10-20" })
    await act(() => queryClient.invalidateQueries())
    await next(/^Gate 1/)
    const kept = within(card.getByRole("region", { name: "What you wrote under “Litmus test result”" }))
    expect(kept.getByText("It matters to everybody downstream.")).toBeInTheDocument()
    await user.click(kept.getByRole("button", { name: "Discard it" }))
    expect(screen.queryByText("It matters to everybody downstream.")).not.toBeInTheDocument()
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

  it("shows what only the server knows about the project plan beside the field it is about", async () => {
    const user = userEvent.setup()
    const facts = candidates.get("WL-3")!.facts.length
    await open(GATE2)
    const card = await next(/^Gate 2/)
    await user.click(card.getByRole("radio", { name: /^Yes, make it a project/ }))
    await user.clear(card.getByLabelText("Project key"))
    await user.type(card.getByLabelText("Project key"), "REQ")
    await user.click(card.getByLabelText("Lead"))
    await user.click(screen.getByRole("option", { name: "Ingerid Solheim" }))
    await user.type(card.getByLabelText("Internal review done by"), "2027-01-15")
    await user.type(card.getByLabelText("Published by"), "2027-02-01")
    await user.click(card.getByRole("button", { name: "Send to Editorial Evaluation" }))
    await waitFor(() => expect(card.getByLabelText("Project key")).toHaveAccessibleDescription(/REQ is reserved\. Choose another key\./))
    expect(candidates.get("WL-3")!.facts).toHaveLength(facts)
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
    expect(await card.findByRole("alert")).toHaveTextContent(/so it is not known whether (this|it) was recorded\. The page has been read again, so look there before you try again\.$/)
    // The answer stays, and so does the reader's place
    expect(card.getByRole("radio", { name: /^Not now/ })).toBeChecked()
    expect(card.getByRole("button", { name: "Record the answer" })).toHaveFocus()
  })

  it("offers to sign in again without losing what was typed", async () => {
    const user = userEvent.setup()
    await open(GATE2)
    const card = await next(/^Gate 2/)
    server.use(http.all("/api/v1/*", () => HttpResponse.json({ error: "unauthorized" }, { status: 401 })))
    await user.click(card.getByRole("radio", { name: /^Not now/ }))
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    const alert = await card.findByRole("alert")
    expect(alert).toHaveTextContent("Your session has ended, so nothing was recorded. Sign in (opens in a new tab), then try again here.")
    const link = within(alert).getByRole("link", { name: "Sign in" })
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
    expect(await card.findByRole("alert")).toHaveTextContent(/^You are not allowed to do this. Nothing was recorded.$/)
  })
})

describe("Editorial Evaluation", () => {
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

  it("tells someone who adopted the idea before somebody else did why they cannot decide", async () => {
    const candidate = candidates.get(RENT)!
    actAs("ingerid")
    assign(candidate, "marit")
    actAs("marit")
    assign(candidate, "liv")
    await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    expect(signOff("Editor").getByText("You adopted this idea before, so someone else has to decide it.")).toBeInTheDocument()
    expect(signOff("Editor").getByText("As it stands, nobody can. Ask an administrator to give someone else the Editor role.")).toBeInTheDocument()
    expect(signOff("Editor").queryByRole("button")).not.toBeInTheDocument()
    // The server says the same to a page that did not know
    const signOffRow = candidate.approvals.find((a) => a.lane === "editorial/editor" && a.state === "awaiting")!
    expect(() => decideEditorial(candidate, signOffRow, { verdict: "approve", revision: signOffRow.subject_revision })).toThrow("You adopted this idea before, so somebody else has to sign it off.")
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
    decideAsRead(c, "editorial/editor", "approve")
    actAs("marit")
    await user.click(signOff("Editor").getByRole("button", { name: "Approve this version" }))
    expect(await signOff("Editor").findByText(/Anaya Rao approved this version/)).toBeInTheDocument()
    expect(card.getByRole("alert")).toHaveTextContent("Nothing was recorded, because Anaya Rao approved the idea “Who can still afford to rent in Tromsø?” after you read it.")
    await waitFor(() => expect(card.getByRole("heading", { level: 2 })).toHaveFocus())
  })

  it("keeps the note, and says who sent the idea back and why, when another Editor did so first", async () => {
    const user = userEvent.setup()
    actAs("marit")
    const sent = sentTo("POST", /\/decide$/)
    await open(EDITORIAL)
    const card = await next("An Editor and the Science Lead each decide")
    await user.type(signOff("Editor").getByLabelText("Note"), "Strong pitch.")
    const c = candidates.get(RENT)!
    const first = c.approvals.find((a) => a.lane === "editorial/editor" && a.state === "awaiting")!
    const undecided = decisionSha(first)
    db.me = { ...db.me, id: "anaya", groups: ["editors"] }
    decideAsRead(c, "editorial/editor", "reject", "Too wide.")
    actAs("marit")
    await user.click(signOff("Editor").getByRole("button", { name: "Approve this version" }))
    const words = await card.findByRole("region", { name: "What you wrote under “Editor decision”" })
    expect(within(words).getByText("Strong pitch.")).toBeInTheDocument()
    expect(card.getByText(/^Nothing was recorded, because Anaya Rao rejected the idea “Who can still afford to rent in Tromsø\?” after you read it: “Too wide\.”/)).toBeInTheDocument()
    expect(first).toMatchObject({ state: "rejected", resolving_actor: "anaya" })
    expect(await sent()).toMatchObject([{ decision_sha256: undecided }])
  })

  it("keeps the note, and says why nobody asks for a sign-off any more, when the other one sent the idea back", async () => {
    const user = userEvent.setup()
    actAs("marit")
    await open(EDITORIAL)
    const card = await next("An Editor and the Science Lead each decide")
    await user.type(signOff("Editor").getByLabelText("Note"), "Strong pitch.")
    actAs("anaya")
    decideAsRead(candidates.get(RENT)!, "editorial/science-lead", "request_changes", "Name the rents.")
    actAs("marit")
    await user.click(signOff("Editor").getByRole("button", { name: "Approve this version" }))
    expect(within(await card.findByRole("region", { name: "What you wrote under “Editor decision”" })).getByText("Strong pitch.")).toBeInTheDocument()
    const says = "Nothing was recorded, because Anaya Rao asked for changes to the idea “Who can still afford to rent in Tromsø?” after you read it, so this sign-off is no longer asked for: “Name the rents.”"
    expect(card.getByText(says, { exact: false })).toBeInTheDocument()
    expect(card.queryByText(/not found/i)).not.toBeInTheDocument()
  })

  it("counts an approval as given when only its answer got lost", async () => {
    const user = userEvent.setup()
    actAs("marit")
    await open(EDITORIAL)
    const card = await next("An Editor and the Science Lead each decide")
    server.use(
      http.post("/api/v1/approvals/:id/decide", async ({ request }) => {
        await getResponse(handlers, request)
        return HttpResponse.error()
      }),
    )
    await user.type(signOff("Editor").getByLabelText("Note"), "Strong pitch.")
    await user.click(signOff("Editor").getByRole("button", { name: "Approve this version" }))
    expect(await signOff("Editor").findByText(/Marit Holt approved this version/)).toBeInTheDocument()
    await waitFor(() => expect(card.getByRole("heading", { level: 2 })).toHaveFocus())
    expect(card.queryByRole("alert")).not.toBeInTheDocument()
    expect(card.queryByRole("region", { name: /^What you wrote/ })).not.toBeInTheDocument()
  })

  it("marks a new litmus test as this round's and folds the earlier one away", async () => {
    const user = userEvent.setup()
    const rent = candidates.get(RENT)!
    actAs("marit")
    decideAsRead(rent, "editorial/editor", "reject", "Too wide.")
    startSelection(rent)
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
    expect(editor.getByRole("alert")).toHaveTextContent("Nothing was decided, because the version under review changed after you read it.")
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

describe("an idea that was sent back", () => {
  const SENT_BACK = "The Editor sent this back. An Editor says what happens next."
  const rent = () => candidates.get(RENT)!
  /** Has marit, an Editor, or anaya, the Science Lead, send the idea back */
  function sendBack(who: "marit" | "anaya" = "marit") {
    const lane = who === "marit" ? "editorial/editor" : "editorial/science-lead"
    actAs(who)
    decideAsRead(rent(), lane, "reject", "Too wide.")
  }
  /** Another Editor than the one who sent it back */
  function asOtherEditor() {
    actAs("jonas")
    db.me.groups = ["editors"]
  }

  it("asks the Editor who sent it back what happens next, on the same page", async () => {
    const user = userEvent.setup()
    actAs("marit")
    const moved = sentTo("POST", /\/WL-6\/selection$/)
    const { queryClient } = await open(EDITORIAL)
    await next("An Editor and the Science Lead each decide")
    const editor = signOff("Editor")
    await user.click(editor.getByRole("button", { name: "Send it back" }))
    expect(editor.getByText("Write the reason first, so the others know what to change.")).toBeInTheDocument()
    await waitFor(() => expect(editor.getByLabelText("Note")).toHaveFocus())
    await user.type(editor.getByLabelText("Note"), "Oslo has the same story.")
    await user.click(editor.getByRole("button", { name: "Send it back" }))

    const card = await next(SENT_BACK)
    await waitFor(() => expect(card.getByRole("heading", { level: 2 })).toHaveFocus())
    expect(card.getByText("Your turn")).toBeInTheDocument()
    expect(card.getByText(/^Marit Holt \(Editor\) sent it back, /)).toBeInTheDocument()
    expect(card.getByText("Oslo has the same story.")).toBeInTheDocument()
    expect(card.getAllByRole("radio").map((r) => r.closest("label")!.textContent)).toEqual([
      expect.stringMatching(/^Have it revised/),
      expect.stringMatching(/^Park it/),
      expect.stringMatching(/^Close it for good/),
    ])
    await user.click(card.getByRole("button", { name: "Record the answer" }))
    expect(card.getByText("Pick one of the answers.")).toBeInTheDocument()
    await user.click(card.getByRole("radio", { name: /Have it revised/ }))
    expect(card.queryByRole("textbox")).not.toBeInTheDocument()
    await user.click(card.getByRole("button", { name: "Start another round of Selection" }))
    const theirs = await next("Ingerid Solheim adds the litmus test result")
    await waitFor(() => expect(theirs.getByRole("heading", { level: 2 })).toHaveFocus())
    expect(theirs.queryByRole("button")).not.toBeInTheDocument()
    expect(await moved()).toHaveLength(1)
    expect(screen.getByText("Marit Holt asked for another round of Selection")).toBeInTheDocument()

    actAs("ingerid")
    await act(() => queryClient.invalidateQueries())
    const mine = await next("Add the litmus test result")
    expect(mine.getByText(/Marit Holt \(Editor\) sent this idea back/)).toBeInTheDocument()
    expect(mine.getByText("Oslo has the same story.")).toBeInTheDocument()
    // Only Gate 2 ends it now
    expect(mine.queryByText(/End this idea|Close/)).not.toBeInTheDocument()
    // What the first round found stays to read, and says that this round needs its own
    expect(within(screen.getByRole("region", { name: "Litmus test" })).getByText("From an earlier round")).toBeInTheDocument()
    expect(within(screen.getByRole("region", { name: "Pre-research" })).getByText("From an earlier round")).toBeInTheDocument()
  })

  it("is parked with a reason, and can still be parked again, revised or closed", async () => {
    const user = userEvent.setup()
    sendBack()
    const parked = sentTo("POST", /\/WL-6\/park$/)
    const closed = sentTo("POST", /\/WL-6\/close$/)
    await open(EDITORIAL)
    let card = await next(SENT_BACK)
    await user.click(card.getByRole("radio", { name: /Park it/ }))
    await user.click(card.getByRole("button", { name: "Park this idea" }))
    const why = card.getByLabelText("Why is it parked?")
    expect(why).toHaveAccessibleDescription(/Write why it is parked\./)
    await waitFor(() => expect(why).toHaveFocus())
    expect(await parked()).toEqual([])
    await user.type(why, "The register opens in March.")
    await user.click(card.getByRole("button", { name: "Park this idea" }))

    card = await next("The Editor parked this idea. An Editor says what happens next.")
    await waitFor(() => expect(card.getByRole("heading", { level: 2 })).toHaveFocus())
    expect(await parked()).toEqual([{ reason: "The register opens in March." }])
    expect(card.getByText(/^Marit Holt parked it, /)).toBeInTheDocument()
    expect(card.getByText("The register opens in March.")).toBeInTheDocument()
    expect(card.getByText("Too wide.")).toBeInTheDocument()
    // A new question: nothing of the last answer is in it
    expect(card.queryAllByRole("radio", { checked: true })).toEqual([])
    expect(card.queryByRole("textbox")).not.toBeInTheDocument()
    expect(card.getByRole("radio", { name: /Have it revised/ })).toBeInTheDocument()
    expect(card.getByRole("radio", { name: /Keep it parked for another reason/ })).toBeInTheDocument()

    await user.click(card.getByRole("radio", { name: /Close it for good/ }))
    await user.click(card.getByRole("button", { name: "Close this idea for good" }))
    expect(card.getByLabelText("Why does it end here?")).toHaveAccessibleDescription(/Write why the idea ends here\./)
    await user.type(card.getByLabelText("Why does it end here?"), "The register never came.")
    await user.click(card.getByRole("button", { name: "Close this idea for good" }))
    const ended = await next("Nothing: this idea was stopped")
    await waitFor(() => expect(ended.getByRole("heading", { level: 2 })).toHaveFocus())
    expect(await closed()).toEqual([{ reason: "The register never came." }])
    expect(ended.getByText(/^Marit Holt closed it after Editorial Evaluation sent it back, .*:$/)).toBeInTheDocument()
    expect(ended.getByText("The register never came.")).toBeInTheDocument()
    for (const line of ["Marit Holt closed the idea", "Marit Holt parked the idea", "Marit Holt (Editor) sent it back"]) {
      expect(screen.getByText(line)).toBeInTheDocument()
    }
  })

  it("tells the person who adopted it whose turn it is, and offers no move, gate or sign-off", async () => {
    const user = userEvent.setup()
    sendBack()
    actAs("ingerid")
    await open(EDITORIAL)
    const card = await next(SENT_BACK)
    expect(card.queryByText("Your turn")).not.toBeInTheDocument()
    expect(card.getByText(/^Marit Holt \(Editor\) sent it back, /)).toBeInTheDocument()
    expect(card.getByText("Too wide.")).toBeInTheDocument()
    expect(card.getByText(/Nobody can answer a gate or sign the idea off before that\./)).toBeInTheDocument()
    expect(card.getByText(/You adopted it, so you take it through Selection again if an Editor asks for that\./)).toBeInTheDocument()
    expect(card.queryByRole("radio")).not.toBeInTheDocument()
    expect(screen.queryByRole("region", { name: /sign-off$/ })).not.toBeInTheDocument()
    expect(screen.queryByText(/both approvals are asked for again/)).not.toBeInTheDocument()

    // The plan can still change, and no approval is there to lose
    await user.click(screen.getByRole("button", { name: "Change the plan" }))
    const plan = within(screen.getByRole("form", { name: "Change the project plan" }))
    expect(plan.queryByText(/approvals/)).not.toBeInTheDocument()
    await user.click(plan.getByRole("button", { name: "Save the plan" }))
    await waitFor(() => expect(screen.queryByRole("form", { name: "Change the project plan" })).not.toBeInTheDocument())
    await next(SENT_BACK)
  })

  it("belongs to the Science Lead when they sent it back, and to no Editor", async () => {
    sendBack("anaya")
    const { queryClient } = await open(EDITORIAL)
    let card = await next("The Science Lead sent this back. The Science Lead says what happens next.")
    expect(card.getAllByRole("radio")).toHaveLength(3)
    actAs("marit")
    await act(() => queryClient.invalidateQueries())
    await waitFor(() => expect(screen.queryByRole("radio")).not.toBeInTheDocument())
    card = await next("The Science Lead sent this back. The Science Lead says what happens next.")
    expect(card.queryByText("Your turn")).not.toBeInTheDocument()
    expect(card.queryByText(/You adopted it/)).not.toBeInTheDocument()
  })

  it("is moved by whoever holds the role now", async () => {
    const user = userEvent.setup()
    sendBack()
    asOtherEditor()
    await open(EDITORIAL)
    const card = await next(SENT_BACK)
    await user.click(card.getByRole("radio", { name: /Have it revised/ }))
    await user.click(card.getByRole("button", { name: "Start another round of Selection" }))
    await next("Ingerid Solheim adds the litmus test result")
  })

  it("keeps the reason, and says why, when the server refuses", async () => {
    const user = userEvent.setup()
    sendBack()
    await open(EDITORIAL)
    const card = await next(SENT_BACK)
    await user.click(card.getByRole("radio", { name: /Close it for good/ }))
    await user.type(card.getByLabelText("Why does it end here?"), "No data.")
    server.use(http.post("/api/v1/intake/:id/close", () => HttpResponse.json({ error: "The Editor sent this back. An Editor says what happens next: revise, park or close." }, { status: 403 }), { once: true }))
    await user.click(card.getByRole("button", { name: "Close this idea for good" }))
    expect(await card.findByRole("alert")).toHaveTextContent("The Editor sent this back. An Editor says what happens next: revise, park or close. Nothing was recorded.")
    expect(card.getByLabelText("Why does it end here?")).toHaveValue("No data.")

    server.use(http.post("/api/v1/intake/:id/close", () => HttpResponse.json({ error: "invalid", fields: { reason: "Say why you are closing this idea." } }, { status: 422 }), { once: true }))
    await user.click(card.getByRole("button", { name: "Close this idea for good" }))
    await waitFor(() => expect(card.getByLabelText("Why does it end here?")).toHaveAccessibleDescription(/Say why you are closing this idea\./))
  })

  it("keeps saying why when another Editor was faster", async () => {
    const user = userEvent.setup()
    sendBack()
    await open(EDITORIAL)
    const card = await next(SENT_BACK)
    await user.click(card.getByRole("radio", { name: /Park it/ }))
    await user.type(card.getByLabelText("Why is it parked?"), "Until March.")
    asOtherEditor()
    startSelection(rent())
    actAs("marit")
    await user.click(card.getByRole("button", { name: "Park this idea" }))
    await next("Ingerid Solheim adds the litmus test result")
    // The reason itself is not lost either
    expect(card.getByRole("region", { name: "What you wrote under “What happens to this idea”" })).toHaveTextContent("Until March.")
    expect(card.getAllByRole("alert")[0]).toHaveTextContent(/^Only an idea that the Editor or the Science Lead sent back can be parked here\..*Nothing was recorded\.$/)
    await waitFor(() => expect(card.getByRole("heading", { level: 2 })).toHaveFocus())
  })

  it("keeps a reason being written when another Editor parks it meanwhile", async () => {
    const user = userEvent.setup()
    sendBack()
    const { queryClient } = await open(EDITORIAL)
    const card = await next(SENT_BACK)
    await user.click(card.getByRole("radio", { name: /Close it for good/ }))
    await user.type(card.getByLabelText("Why does it end here?"), "No data.")
    asOtherEditor()
    parkCandidate(rent(), "The register opens in March.")
    actAs("marit")
    await act(() => queryClient.invalidateQueries())
    await next("The Editor parked this idea. An Editor says what happens next.")
    expect(card.getByText(/^Jonas Berg parked it, /)).toBeInTheDocument()
    expect(card.getByLabelText("Why does it end here?")).toHaveValue("No data.")
    expect(card.getByLabelText("Why does it end here?")).toHaveFocus()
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

  it("keeps what is being written, and says why it is not saved, when the idea ends meanwhile", async () => {
    const user = userEvent.setup()
    const rent = candidates.get(RENT)!
    actAs("marit")
    decideAsRead(rent, "editorial/editor", "reject", "Too wide.")
    actAs("ingerid")
    await open(EDITORIAL)
    await user.click(await screen.findByRole("button", { name: "Change the plan" }))
    const plan = within(screen.getByRole("form", { name: "Change the project plan" }))
    await user.clear(plan.getByLabelText("Project name"))
    await user.type(plan.getByLabelText("Project name"), "Rent in Tromsø")
    await user.click(screen.getByRole("button", { name: "Add source" }))
    const source = within(screen.getByRole("form", { name: "Add a source" }))
    await user.type(source.getByLabelText("Title"), "Rent index")
    actAs("marit")
    closeCandidate(rent, "Oslo has the same story.")
    actAs("ingerid")

    await user.click(plan.getByRole("button", { name: "Save the plan" }))
    await next("Nothing: this idea was stopped")
    expect(plan.getByRole("alert")).toHaveTextContent(/Nothing was recorded\.$/)
    expect(plan.getByLabelText("Project name")).toHaveValue("Rent in Tromsø")
    await user.click(source.getByRole("button", { name: "Add the source" }))
    expect(await source.findByRole("alert")).toHaveTextContent(/Nothing was recorded\.$/)
    expect(source.getByLabelText("Title")).toHaveValue("Rent index")
    // Closing the forms leaves the dossier to read
    await user.click(plan.getByRole("button", { name: "Cancel" }))
    await user.click(source.getByRole("button", { name: "Cancel" }))
    expect(screen.queryByRole("button", { name: /Change the plan|Add source/ })).not.toBeInTheDocument()
  })

  it("keeps a source being written when the list of sources cannot be read again", async () => {
    const user = userEvent.setup()
    const { queryClient } = await open(GATE2)
    await user.click(await screen.findByRole("button", { name: "Add source" }))
    const field = within(screen.getByRole("form", { name: "Add a source" })).getByLabelText("Title")
    await user.type(field, "Station register")
    server.use(http.get("/api/v1/ideas/:id/sources", () => HttpResponse.json({ error: "the server is restarting" }, { status: 500 })))
    recordFact(candidates.get("WL-3")!, "idea.updated", "ada")
    await act(() => queryClient.invalidateQueries())
    expect(await screen.findByText("Couldn't load the sources.")).toBeInTheDocument()
    expect(field).toBeInTheDocument()
    expect(field).toHaveValue("Station register")
    expect(field).toHaveFocus()
  })

  it("leaves the focus where the reader writes when a new source is in", async () => {
    const user = userEvent.setup()
    actAs("ingerid")
    await open(EDITORIAL)
    await user.click(await screen.findByRole("button", { name: "Change the plan" }))
    await user.click(screen.getByRole("button", { name: "Add source" }))
    const source = within(screen.getByRole("form", { name: "Add a source" }))
    await user.type(source.getByLabelText("Title"), "Rent index")
    await user.click(source.getByRole("button", { name: "Add the source" }))
    await user.click(source.getByRole("button", { name: "Confirm" }))
    const project = screen.getByLabelText("Project name")
    project.focus()
    expect(await screen.findByRole("button", { name: "Add source" })).toBeInTheDocument()
    await frames()
    expect(project).toHaveFocus()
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
    expect(await litmus.findByRole("article", { name: /^Litmus test of 12 October/ })).toHaveTextContent("Strong fit once narrowed to one region.")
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
