import { act, fireEvent, screen, waitFor, within } from "@testing-library/react"
import { http, HttpResponse } from "msw"
import { describe, expect, it } from "vitest"
import type { components } from "@/api/schema"
import { server } from "@/mocks/node"
import { renderApp } from "@/test/render"

type Home = components["schemas"]["HomeResponse"]

function serveHome(home: Home) {
  server.use(http.get("/api/v1/home", () => HttpResponse.json(home)))
}

const CARD = { project: "p1", name: "Worklode", key: "WL", role: "", signal: "", in_progress: 0, in_review: 0, blocked: 0, crew: [], crew_more: 0 }

describe("Home (WL-REQ-346)", () => {
  it("shows each project as one link with its role, signal, counts, Crew and last activity, in the server's order", async () => {
    await renderApp("/")
    expect(await screen.findByRole("heading", { level: 1, name: "Home" })).toBeInTheDocument()
    const projects = await screen.findByRole("region", { name: "Projects" })
    const [first, second] = within(projects).getAllByRole("link")
    expect(first).toHaveAttribute("href", "/projects/p1")
    for (const fact of ["Worklode", "WL", "Lead", "2 approvals awaiting you", "In progress 4", "In review 1", "Blocked 0", "+2", "Last activity 2026-10-05 09:30"]) {
      expect(first).toHaveTextContent(fact)
    }
    expect(first).toHaveAccessibleName(/Crew: Stig Bakken, Ada Lovelace, Bob, Grace Hopper, Alan Turing and 2 more/)
    expect(second).toHaveAttribute("href", "/projects/p2")
    for (const fact of ["Member", "You are on this project", "No activity yet"]) expect(second).toHaveTextContent(fact)
  })

  it("claims no role, signal or brief when nobody is signed in", async () => {
    serveHome({ mode: "open", cards: [CARD] })
    await renderApp("/")
    const card = await screen.findByRole("link", { name: /In progress 0/ })
    expect(card).not.toHaveTextContent(/Lead|Member|awaiting|You /)
    expect(screen.queryByText("Morning Brief")).not.toBeInTheDocument()
  })

  it("says so when there are no projects at all", async () => {
    serveHome({ mode: "open", cards: [] })
    await renderApp("/")
    expect(await screen.findByText("No projects yet.")).toBeInTheDocument()
  })

  it("points a person on no project at the full list", async () => {
    serveHome({ mode: "empty", cards: [] })
    await renderApp("/")
    expect(await screen.findByText(/You are not on any project yet\./)).toBeInTheDocument()
    expect(screen.getByRole("link", { name: "Browse all projects" })).toHaveAttribute("href", "/projects")
  })

  it("offers a retry when it cannot load", async () => {
    server.use(http.get("/api/v1/home", () => HttpResponse.json({ error: "boom" }, { status: 500 })))
    await renderApp("/")
    expect(await screen.findByText("Couldn't load Home.")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument()
  })
})

describe("Morning Brief (WL-REQ-1768)", () => {
  it("puts what needs the person first and routine work in a count", async () => {
    await renderApp("/")
    const brief = await screen.findByRole("region", { name: "Morning Brief" })
    expect(within(brief).getByRole("link", { name: "Worklode" })).toHaveAttribute("href", "/projects/p1")
    expect(within(brief).getByText("Ship the migration first")).toBeInTheDocument()
    const order = [
      "2 approvals awaiting you",
      "Assigned to you: WL-102 Choose the retention window",
      "Ada Lovelace marked WL-90 Ship the exporter done",
      "2 added to the crew",
      "The claim on WL-91 Backfill the index ran out",
    ]
    const lines = within(brief).getAllByRole("listitem").filter((li) => !li.closest("details")).map((li) => li.textContent)
    expect(lines).toHaveLength(order.length)
    lines.forEach((line, i) => expect(line).toMatch(new RegExp(`^${order[i]}`)))
    expect(within(brief).getByRole("link", { name: "2 approvals awaiting you" })).toHaveAttribute("href", "/reviews")
    expect(within(brief).getByRole("link", { name: "WL-90 Ship the exporter" })).toHaveAttribute("href", "/projects/p1/feature/90")
    expect(within(brief).getByText("3 routine updates")).toBeInTheDocument()
    expect(within(brief).getByRole("link", { name: "Activity" })).toHaveAttribute("href", "/projects/p1/activity")
  })

  it("counts events of one kind in one line that opens to say who and what", async () => {
    await renderApp("/")
    const many = await screen.findByText("2 added to the crew")
    const fold = many.closest("details")!
    expect(fold.open).toBe(false)
    fireEvent.click(many)
    expect(fold.open).toBe(true)
    expect(within(fold).getAllByRole("listitem").map((li) => li.querySelector("p")?.textContent)).toEqual([
      "Stig Bakken added Grace Hopper to the crew as engineer",
      "Stig Bakken added Alan Turing to the crew as editor",
    ])
  })

  it("moves the boundary to the cutoff shown, then keeps only what still needs the person", async () => {
    let sent: unknown
    server.events.on("request:start", ({ request }) => {
      if (request.method === "POST") void request.clone().json().then((body) => (sent = body))
    })
    await renderApp("/")
    const brief = await screen.findByRole("region", { name: "Morning Brief" })
    fireEvent.click(within(brief).getByRole("button", { name: "Reviewed through now" }))
    expect(sent).toBeUndefined()
    fireEvent.click(within(brief).getByRole("button", { name: "Confirm" }))

    // The button is disabled by now, so the answer takes the focus
    const answer = await screen.findByText("Reviewed. Your next brief starts from here.")
    expect(answer).toHaveFocus()
    expect(sent).toEqual({ cutoff: 412 })
    await waitFor(() => expect(screen.queryByText("3 routine updates")).not.toBeInTheDocument())
    expect(screen.queryByText("2 added to the crew")).not.toBeInTheDocument()
    expect(screen.getByText(/^Assigned to you: WL-102/)).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "Reviewed through now", description: "Nothing has happened since your last review." })).toHaveAttribute("aria-disabled", "true")
    server.events.removeAllListeners()
  })

  it("shows the server's reason when the review is refused", async () => {
    server.use(http.post("/api/v1/home/reviewed", () => HttpResponse.json({ error: "cutoff is beyond what has been recorded" }, { status: 422 })))
    await renderApp("/")
    fireEvent.click(await screen.findByRole("button", { name: "Reviewed through now" }))
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("Cutoff is beyond what has been recorded.")
    expect(screen.queryByText(/^Reviewed\. /)).not.toBeInTheDocument()
  })

  it("says when it was cut short and when nothing needs the person", async () => {
    serveHome({ mode: "actor", cards: [CARD], brief: { cutoff: 9, cutoff_at: "2026-10-05T08:00:30Z", can_review: true, truncated: true, shown: 2000, groups: [] } })
    await renderApp("/")
    expect(await screen.findByText(/^More has happened since your last review/)).toHaveTextContent("This one covers the oldest 2000 events until 2026-10-05 08:00 UTC. The rest comes once you have marked these as reviewed.")
    expect(screen.getByText("Nothing in this part is about your projects.")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "Reviewed through now" })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "Reviewed through these events" }))
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }))
    expect(await screen.findByText("Reviewed until 2026-10-05 08:00 UTC. The brief goes on from there.")).toHaveFocus()
  })

  it("asks again when the brief changed under the question, and clears only what it showed", async () => {
    const brief = (cutoff: number, cutoff_at: string) => ({ mode: "actor" as const, cards: [CARD], brief: { cutoff, cutoff_at, can_review: true, truncated: false, shown: 1, groups: [] } })
    serveHome(brief(9, "2026-10-05T08:00:30Z"))
    const { queryClient } = await renderApp("/")
    expect(await screen.findByText(/^Clears what happened until/)).toHaveTextContent("Clears what happened until 2026-10-05 08:00 UTC. What came later is in your next brief. What needs you stays.")
    fireEvent.click(screen.getByRole("button", { name: "Reviewed through now" }))
    serveHome(brief(12, "2026-10-05T09:30:00Z"))
    await act(() => queryClient.refetchQueries({ queryKey: ["home"] }))
    expect(await screen.findByText(/^Clears what happened until 2026-10-05 09:30 UTC/)).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "Confirm" })).not.toBeInTheDocument()
  })

  it("counts one routine update in the singular", async () => {
    const group = { project: "p1", name: "Worklode", focus_note: "", needs_you: [], outcomes: [], stopped: [], routine: 1 }
    serveHome({ mode: "actor", cards: [CARD], brief: { cutoff: 9, can_review: true, truncated: false, shown: 1, groups: [group] } })
    await renderApp("/")
    expect(await screen.findByText("1 routine update")).toBeInTheDocument()
  })
})
