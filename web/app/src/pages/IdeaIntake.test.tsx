import { act, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { http, HttpResponse } from "msw"
import { afterEach, describe, expect, it } from "vitest"
import { candidates, decideAsRead } from "@/mocks/candidates"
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

  it.each([["the author", "tomas"], ["whoever adopted it", "liv"]])("lets %s delete an adopted idea until Selection starts", async (_who, actor) => {
    candidates.get("WL-5")!.task.assignee = "liv"
    actAs(actor)
    await open(NEW)
    expect(await screen.findByRole("button", { name: "Delete this idea" })).toBeInTheDocument()
  })

  it("has no Delete once Selection has started", async () => {
    await open(GATE2)
    await next(/answers Gate 2/)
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
  it("tells someone who did not adopt the idea who acts, and offers them no act", async () => {
    actAs("jonas")
    await open(GATE2)
    const card = await next("Sam Vik answers Gate 2: is this worth a full project?")
    expect(card.getByText("Only Sam Vik, who adopted this idea, can do this.")).toBeInTheDocument()
    expect(card.queryByRole("radio")).not.toBeInTheDocument()
    expect(card.queryByText("Someone else should take it on")).not.toBeInTheDocument()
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
  it("tells the person who adopted it whose turn it is, and offers no move, gate or sign-off", async () => {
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
